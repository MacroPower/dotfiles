// Package skill finds an installed skill of Claude Code, and it tells a
// session when another version of the skill replaced the one that the
// session loaded.
//
// Claude Code does not read a skill again while a session runs, and a
// compaction puts the text that the session loaded back into the context.
// But a home-manager switch can replace the skill in that time. So the
// state of a run holds the version that each session loaded. [Skill.Load]
// updates that record, and [Skill.Reread] returns the instruction for a
// session whose text is out of date.
package skill

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	// ConfigDir is the environment variable that names the config
	// directory of Claude Code. The directory is ~/.claude without it.
	ConfigDir = "CLAUDE_CONFIG_DIR"

	// main is the file that holds the text of a skill.
	main = "SKILL.md"
)

// Skill is an installed skill. Create instances with [Find].
type Skill struct {
	name string
	dir  string
}

// Find returns the skill of a name in the config directory of Claude
// Code. The paths of the skill keep the links of that directory, because
// a path in the Nix store names one version of the skill. Find does not
// check that the skill exists.
func Find(name string) (Skill, error) {
	config := os.Getenv(ConfigDir)
	if config == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return Skill{}, fmt.Errorf("finding the config directory of Claude Code: %w", err)
		}

		config = filepath.Join(home, ".claude")
	}

	return Skill{name: name, dir: filepath.Join(config, "skills", name)}, nil
}

// Reference returns the path of a file in the references directory of the
// skill.
func (s Skill) Reference(name string) string {
	return filepath.Join(s.dir, "references", name)
}

// Version returns the version of the text that the skill gives a session.
// It is a hash of SKILL.md and of each markdown file of the references
// directory. A skill without a SKILL.md has a version too.
func (s Skill) Version() (string, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, "references"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("listing the reference files of the skill: %w", err)
	}

	files := []string{filepath.Join(s.dir, main)}

	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".md") {
			files = append(files, s.Reference(entry.Name()))
		}
	}

	version := sha256.New()

	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("reading the text of the skill: %w", err)
		}

		digest := sha256.Sum256(text)

		version.Write([]byte(filepath.Base(file)))
		version.Write(digest[:])
	}

	return hex.EncodeToString(version.Sum(nil))[:12], nil
}

// Load records in loaded the version of the text that a session loaded.
// loaded maps each session to its version. An empty session stands for a
// command outside a session, and Load does not record it.
//
// The session loaded the text immediately before its first command, so
// that command records the installed version. When a later command finds
// another version, Load replaces the record with an empty text, which
// does not equal any version. The session then follows the text that
// [Skill.Reread] names in place of the one that it loaded. So Reread
// returns its instruction from then on, even after a switch installs the
// loaded version again.
func (s Skill) Load(loaded map[string]string, session string) error {
	if session == "" {
		return nil
	}

	version, err := s.Version()
	if err != nil {
		return err
	}

	held, ok := loaded[session]

	switch {
	case !ok:
		loaded[session] = version
	case held != version:
		loaded[session] = ""
	}

	return nil
}

// Reread returns the instruction to read SKILL.md again. The text is
// empty while the session follows the version that it loaded, and for a
// session that loaded does not hold.
//
// A compaction can drop the text that a session read again. So every line
// of the session repeats the instruction, and it names the installed
// version. The session can then tell whether its context still holds that
// version.
func (s Skill) Reread(loaded map[string]string, session string) (string, error) {
	held, ok := loaded[session]
	if !ok {
		return "", nil
	}

	version, err := s.Version()
	if err != nil || held == version {
		return "", err
	}

	return fmt.Sprintf(
		"The installed %s skill changed after this session loaded it. Unless your context still holds the whole text of"+
			" version %s of %s, read that file now. A summary that says you read it does not count. Follow that file in"+
			" place of the text that the session loaded, which a compaction puts back into your context. Also read each"+
			" file of the references directory again before you follow it. Then: ",
		s.name,
		version,
		filepath.Join(s.dir, main),
	), nil
}
