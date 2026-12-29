package launch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
)

// schemaExt is the extension of the file that holds the schema of a
// result.
const schemaExt = ".schema.json"

var (
	// ErrSchema reports a schema that the check does not support.
	ErrSchema = errors.New("invalid schema")

	// errEncoding reports a file that does not hold UTF-8 text.
	errEncoding = errors.New("the text is not valid UTF-8")
)

// Check returns each fault of the result in file. The schema of the
// result lies beside file, with the extension .schema.json in place of
// the extension of file.
func Check(file string) ([]string, error) {
	text, err := os.ReadFile(strings.TrimSuffix(file, filepath.Ext(file)) + schemaExt)
	if err != nil {
		return nil, fmt.Errorf("reading the schema: %w", err)
	}

	_, found, err := load(file, string(text))

	return found, err
}

// load returns the result in file and its faults. The result is empty
// when it has a fault.
func load(file, schema string) (json.RawMessage, []string, error) {
	node, err := parseSchema(schema)
	if err != nil {
		return nil, nil, err
	}

	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, []string{file + " does not exist"}, nil
	}

	if err != nil {
		return nil, nil, fmt.Errorf("reading the result: %w", err)
	}

	value, err := decode(data)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s does not hold JSON: %v", file, err)}, nil
	}

	found := node.faults(value, "the result")
	if len(found) > 0 {
		return nil, found, nil
	}

	return data, nil, nil
}

// decode returns the value of a JSON text, with a [json.Number] for each
// number. The error of a text that is not JSON names the position of the
// fault.
func decode(data []byte) (any, error) {
	if !utf8.Valid(data) {
		return nil, errEncoding
	}

	// Unmarshal rejects text after the value, which a Decoder leaves
	// unread.
	var raw json.RawMessage

	err := json.Unmarshal(data, &raw)

	var syntax *json.SyntaxError

	if errors.As(err, &syntax) {
		// Offset counts the bytes up to and including the faulty one.
		before := data[:max(syntax.Offset-1, 0)]
		line := bytes.Count(before, []byte("\n")) + 1
		column := utf8.RuneCount(before[bytes.LastIndexByte(before, '\n')+1:]) + 1

		return nil, fmt.Errorf("%w: line %d column %d", err, line, column)
	}

	if err != nil {
		return nil, fmt.Errorf("reading the text: %w", err)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var value any

	err = dec.Decode(&value)
	if err != nil {
		return nil, fmt.Errorf("reading the value: %w", err)
	}

	return value, nil
}

// schemaNode is the part of JSON Schema that the loops use.
type schemaNode struct {
	Items      *schemaNode       `json:"items"`
	Type       string            `json:"type"`
	Enum       []json.RawMessage `json:"enum"`
	Properties properties        `json:"properties"`
	Required   []string          `json:"required"`

	// MinLength counts the characters of a string without the white
	// space around them.
	MinLength int `json:"minLength"`
	MinItems  int `json:"minItems"`
}

// property is one field of an object.
type property struct {
	schema *schemaNode
	name   string
}

// properties holds the fields of an object in the order of the schema,
// so that the faults of a result have the same order on each run.
type properties []property

// UnmarshalJSON implements [json.Unmarshaler].
func (p *properties) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))

	open, err := dec.Token()
	if err != nil {
		return fmt.Errorf("reading the properties: %w", err)
	}

	if open != json.Delim('{') {
		return fmt.Errorf("%w: properties must be an object", ErrSchema)
	}

	*p = properties{}

	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return fmt.Errorf("reading the name of a property: %w", err)
		}

		var node *schemaNode

		err = dec.Decode(&node)
		if err != nil {
			return fmt.Errorf("reading the property %v: %w", key, err)
		}

		*p = append(*p, property{name: fmt.Sprint(key), schema: node})
	}

	return nil
}

// parseSchema reads a schema, and it refuses a schema that lacks a
// keyword that the check reads.
func parseSchema(text string) (*schemaNode, error) {
	var node *schemaNode

	err := json.Unmarshal([]byte(text), &node)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSchema, err)
	}

	err = node.validate()
	if err != nil {
		return nil, err
	}

	return node, nil
}

// validate reports a schema that the check cannot apply.
func (s *schemaNode) validate() error {
	if s == nil {
		return fmt.Errorf("%w: a schema must be an object", ErrSchema)
	}

	switch s.Type {
	case "string", "integer", "boolean":
		return nil
	case "array":
		return s.Items.validate()
	case "object":
		if s.Properties == nil || s.Required == nil {
			return fmt.Errorf("%w: an object needs properties and required", ErrSchema)
		}

		for _, p := range s.Properties {
			err := p.schema.validate()
			if err != nil {
				return fmt.Errorf("property %s: %w", p.name, err)
			}
		}

		return nil

	default:
		return fmt.Errorf("%w: unsupported type %q", ErrSchema, s.Type)
	}
}

// faults returns each way in which a value of [decode] does not match
// the schema. where names the value in the faults.
func (s *schemaNode) faults(value any, where string) []string {
	if !s.typed(value) {
		return []string{fmt.Sprintf("%s must have the type %s", where, s.Type)}
	}

	if s.Enum != nil && !s.listed(value) {
		listed := make([]string, 0, len(s.Enum))
		for _, entry := range s.Enum {
			listed = append(listed, string(entry))
		}

		return []string{fmt.Sprintf("%s must be one of %s", where, strings.Join(listed, ", "))}
	}

	var found []string

	switch value := value.(type) {
	case string:
		if utf8.RuneCountInString(strings.TrimSpace(value)) < s.MinLength {
			found = append(found, where+" must not be empty")
		}

	case []any:
		if len(value) < s.MinItems {
			found = append(found, fmt.Sprintf("%s must hold at least %d entries", where, s.MinItems))
		}

		for n, item := range value {
			found = append(found, s.Items.faults(item, fmt.Sprintf("%s[%d]", where, n))...)
		}

	case map[string]any:
		for _, name := range s.Required {
			if _, ok := value[name]; !ok {
				found = append(found, fmt.Sprintf("%s lacks the field %s", where, name))
			}
		}

		for _, p := range s.Properties {
			if field, ok := value[p.name]; ok {
				found = append(found, p.schema.faults(field, where+"."+p.name)...)
			}
		}
	}

	return found
}

// typed reports whether a value has the type of the schema.
func (s *schemaNode) typed(value any) bool {
	switch value := value.(type) {
	case string:
		return s.Type == "string"
	case bool:
		return s.Type == "boolean"
	case json.Number:
		// A number with a fraction or an exponent is not an integer,
		// even when its value is whole.
		return s.Type == "integer" && !strings.ContainsAny(value.String(), ".eE")
	case []any:
		return s.Type == "array"
	case map[string]any:
		return s.Type == "object"
	default:
		return false
	}
}

// listed reports whether the enum of the schema holds a value.
func (s *schemaNode) listed(value any) bool {
	return slices.ContainsFunc(s.Enum, func(entry json.RawMessage) bool {
		want, err := decode(entry)

		return err == nil && reflect.DeepEqual(value, want)
	})
}
