package review

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	// avenDBEnv names the JSON file in which the stub of aven keeps its
	// [avenDB].
	avenDBEnv = "AVEN_DB"

	// avenFailEnv names a file that holds the name of one command. The stub
	// fails that command one time. A number after the name, such as
	// "note 1", lets that many calls of the command pass first.
	avenFailEnv = "AVEN_FAIL"
)

// avenDB is the database of the stub of aven.
type avenDB struct {
	// Projects maps the key of each project to the prefix of its refs.
	Projects map[string]string    `json:"projects"`
	Tasks    map[string]*stubTask `json:"tasks"`
	Labels   []string             `json:"labels"`

	// Log holds the arguments of each command that the stub ran.
	Log [][]string `json:"log"`
}

// stubTask is a task of the stub of aven.
type stubTask struct {
	Metadata    map[string]string `json:"metadata"`
	Title       string            `json:"title"`
	Project     string            `json:"project"`
	Status      string            `json:"status"`
	Priority    string            `json:"priority"`
	Description string            `json:"description"`

	// Epic is the ref of the epic that holds the task.
	Epic   string   `json:"epic"`
	Labels []string `json:"labels"`
	Notes  []string `json:"notes"`

	// NoteIDs holds the ID of each note, and Noted counts the notes that the
	// task ever got.
	NoteIDs []string `json:"note_ids"`
	Noted   int      `json:"noted"`

	Related   []string `json:"related"`
	DependsOn []string `json:"depends_on"`
	Deleted   bool     `json:"deleted"`
	IsEpic    bool     `json:"is_epic"`
}

// stubError is the error that ends a command of the stub.
type stubError string

// Error implements error.
func (e stubError) Error() string { return string(e) }

// must ends the stub when an operation on its own files fails.
func must(err error) {
	if err != nil {
		panic(err)
	}
}

// avenStub answers the aven commands that the program runs, and it returns
// the exit status.
func avenStub(args []string) int {
	err := runAvenStub(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)

		return 1
	}

	return 0
}

func runAvenStub(args []string) error {
	file := os.Getenv(avenDBEnv)
	data, err := os.ReadFile(file)
	must(err)

	var db avenDB

	must(json.Unmarshal(data, &db))

	db.Log = append(db.Log, args)

	err = failOnce(args[0])
	if err == nil {
		err = db.run(args)
	}

	data, encoding := json.Marshal(db)
	must(encoding)
	must(os.WriteFile(file, data, 0o644))

	return err
}

// failOnce fails the command that the file of avenFailEnv names.
func failOnce(command string) error {
	file := os.Getenv(avenFailEnv)

	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	must(err)

	failing, passing, counted := strings.Cut(strings.TrimSpace(string(data)), " ")
	if failing != command {
		return nil
	}

	if counted {
		n, err := strconv.Atoi(passing)
		must(err)

		if n > 0 {
			must(os.WriteFile(file, fmt.Appendf(nil, "%s %d", failing, n-1), 0o644))

			return nil
		}
	}

	must(os.Remove(file))

	return stubError("the stub fails " + command + " one time")
}

// flagValues returns each value of a flag that can repeat.
func flagValues(args []string, name string) []string {
	var values []string

	for n, arg := range args[:len(args)-1] {
		if arg == name {
			values = append(values, args[n+1])
		}
	}

	return values
}

// flagValue returns the value of a flag, or an empty text.
func flagValue(args []string, name string) string {
	return strings.Join(flagValues(args, name), "")
}

// find returns the ref of a task as the stub holds it. aven finds a task by
// the part of its ref after the prefix, so the ref from before a move to
// another project still names the task.
func (db *avenDB) find(ref string) (string, error) {
	prefix, suffix, _ := strings.Cut(strings.ToUpper(ref), "-")

	for known := range db.Tasks {
		_, held, _ := strings.Cut(known, "-")
		for _, p := range db.Projects {
			if p == prefix && held == suffix {
				return known, nil
			}
		}
	}

	return "", stubError("error unknown-ref input=" + ref)
}

// row returns a task as aven list prints it.
func (db *avenDB) row(ref string) map[string]any {
	t := db.Tasks[ref]

	var parent any

	if t.Epic != "" {
		parent = map[string]any{"ref": t.Epic}
	}

	return map[string]any{
		"ref": ref, "title": t.Title, "project": t.Project, "status": t.Status, "priority": t.Priority,
		"labels": t.Labels, "deleted": t.Deleted, "is_epic": t.IsEpic, "epic_parent": parent,
	}
}

func (db *avenDB) run(args []string) error {
	switch args[0] {
	case "project":
		for key, prefix := range db.Projects {
			fmt.Printf("%s prefix=%s name=%q\n", key, prefix, key)
		}

		return nil

	case "label":
		if args[1] == "create" {
			db.Labels = append(db.Labels, args[2])
		} else {
			fmt.Println(strings.Join(db.Labels, "\n"))
		}

		return nil

	case "list":
		return db.list(args)
	case "add":
		return db.add(args)
	case "related", "epic":
		return db.link(args)
	}

	ref, err := db.find(args[1])
	if err != nil {
		return err
	}

	switch args[0] {
	case "show":
		db.show(ref)

		return nil

	case "context":
		fmt.Printf("context %s\n%s\n", ref, db.Tasks[ref].Description)

		return nil

	case "note":
		text, err := io.ReadAll(os.Stdin)
		must(err)

		t := db.Tasks[ref]
		t.Noted++
		id := fmt.Sprintf("N%d", t.Noted)
		t.Notes, t.NoteIDs = append(t.Notes, string(text)), append(t.NoteIDs, id)

		fmt.Printf("noted %s note=%s\n", ref, id)

		return nil

	case "note-delete":
		t := db.Tasks[ref]
		if n := slices.Index(t.NoteIDs, args[2]); n >= 0 {
			t.Notes, t.NoteIDs = slices.Delete(t.Notes, n, n+1), slices.Delete(t.NoteIDs, n, n+1)
		}

		return nil

	case "edit":
		return db.edit(ref, args)
	default:
		return stubError("the stub does not know the command " + args[0])
	}
}

func (db *avenDB) list(args []string) error {
	open, status := slices.Contains(args, "--open"), flagValue(args, "--status")
	if open && status != "" {
		return stubError("the argument '--open' cannot be used with '--status <STATUS>'")
	}

	refs := make([]string, 0, len(db.Tasks))
	for ref := range db.Tasks {
		refs = append(refs, ref)
	}

	slices.Sort(refs)

	rows := []any{}

	for _, ref := range refs {
		t := db.Tasks[ref]
		priority, label := flagValue(args, "--priority"), flagValue(args, "--label")

		switch {
		case t.Deleted, t.Project != flagValue(args, "--project"),
			open && !slices.Contains(openStatuses, t.Status),
			status != "" && t.Status != status,
			priority != "" && t.Priority != priority,
			label != "" && !slices.Contains(t.Labels, label),
			slices.Contains(args, "--epics") && !t.IsEpic:
			continue
		}

		rows = append(rows, db.row(ref))
	}

	must(json.NewEncoder(os.Stdout).Encode(rows))

	return nil
}

func (db *avenDB) show(ref string) {
	t := db.Tasks[ref]
	after, before := []avenRef{}, []avenRef{}

	for _, other := range t.DependsOn {
		after = append(after, avenRef{Ref: other})
	}

	for other, o := range db.Tasks {
		if slices.Contains(o.DependsOn, ref) {
			before = append(before, avenRef{Ref: other})
		}
	}

	must(json.NewEncoder(os.Stdout).Encode(map[string]any{
		"task": db.row(ref), "description": t.Description, "metadata": t.Metadata,
		"dependencies": map[string]any{"depends_on": after, "blocks": before},
	}))
}

// link runs the commands related add and epic add.
func (db *avenDB) link(args []string) error {
	from, err := db.find(args[2])
	if err != nil {
		return err
	}

	to, err := db.find(args[3])
	if err != nil {
		return err
	}

	a, b := db.Tasks[from], db.Tasks[to]

	switch {
	case args[0] == "related" && slices.Contains(a.Related, to):
		return nil
	case args[0] == "related":
		a.Related = append(a.Related, to)
		b.Related = append(b.Related, from)

		return nil

	case a.Epic != "" && a.Epic != to:
		return stubError("error epic-child-already-linked")
	case a.Project != b.Project:
		return stubError("error epic-cross-project")
	}

	a.Epic = to

	return nil
}

func (db *avenDB) add(args []string) error {
	// The stub takes the title only after two hyphens, so a test fails when
	// the program passes a title that aven can read as an option.
	n := slices.Index(args, "--")
	if n < 0 {
		return stubError("the title does not follow --")
	}

	labels := flagValues(args, "--label")
	for _, label := range labels {
		if !slices.Contains(db.Labels, label) {
			return stubError("error unknown-label input=" + label)
		}
	}

	text, err := io.ReadAll(os.Stdin)
	must(err)

	made := 1

	for ref := range db.Tasks {
		if strings.Contains(ref, "-N") {
			made++
		}
	}

	project := flagValue(args, "--project")
	ref := fmt.Sprintf("%s-N%03d", db.Projects[project], made)
	db.Tasks[ref] = &stubTask{
		Title: args[n+1], Project: project, Status: "inbox", Priority: "none", Labels: labels,
		Description: string(text), Metadata: map[string]string{},
	}

	fmt.Printf("created %s project=%s status=inbox priority=none title=%q\n", ref, project, args[n+1])

	return nil
}

func (db *avenDB) edit(ref string, args []string) error {
	t := db.Tasks[ref]

	for _, pair := range flagValues(args, "--metadata") {
		key, value, _ := strings.Cut(pair, "=")
		t.Metadata[key] = value
	}

	for _, key := range flagValues(args, "--remove-metadata") {
		if _, ok := t.Metadata[key]; !ok {
			return stubError("error unknown-metadata key=" + key)
		}

		delete(t.Metadata, key)
	}

	if status := flagValue(args, "--status"); status != "" {
		t.Status = status
	}

	if priority := flagValue(args, "--priority"); priority != "" {
		t.Priority = priority
	}

	if project := flagValue(args, "--project"); project != "" {
		db.move(ref, project)
	}

	return nil
}

// move moves a task to another project, which also changes the prefix of
// its ref.
func (db *avenDB) move(ref, project string) {
	_, suffix, _ := strings.Cut(ref, "-")
	t := db.Tasks[ref]
	t.Project = project

	delete(db.Tasks, ref)

	db.Tasks[db.Projects[project]+"-"+suffix] = t
}

// gitStub answers the git commands of a test that does not check the work
// clone or a worktree, and it returns the exit status. A clone is a
// directory with a HEAD file, and a worktree is a directory.
func gitStub(args []string) int {
	last := args[len(args)-1]

	var err error

	switch strings.Join(args[:min(2, len(args))], " ") {
	case "worktree list":
		var dir string

		dir, err = os.Getwd()
		fmt.Printf("worktree %s\nHEAD 0\nbranch refs/heads/main\n", dir)

	case "symbolic-ref --short":
		fmt.Println("main")
	case "rev-parse --verify", "fetch -q", "worktree prune":
	case "clone -q":
		err = os.MkdirAll(last, 0o755)
		if err == nil {
			err = os.WriteFile(filepath.Join(last, "HEAD"), nil, 0o644)
		}

	case "worktree add":
		err = os.MkdirAll(args[len(args)-2], 0o755)
	case "worktree remove":
		err = os.RemoveAll(last)
	default:
		err = stubError("the stub does not know git " + strings.Join(args, " "))
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, err)

		return 1
	}

	return 0
}
