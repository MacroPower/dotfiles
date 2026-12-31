package closer

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

// avenDBEnv names the JSON file in which the stub of aven keeps its
// [avenDB].
const avenDBEnv = "AVEN_DB"

// avenDB is the database of the stub of aven.
type avenDB struct {
	// Tasks holds the tasks. The stub answers for another ref as for an open
	// task without a label, except for a ref that starts with NOPE, which it
	// does not know.
	Tasks map[string]*stubTask `json:"tasks"`

	// Fail names each command that fails until the test removes it, such as
	// "note", or "edit APP-0001" for one task.
	Fail map[string]bool `json:"fail"`

	// Labels holds the labels that aven knows.
	Labels []string `json:"labels"`

	// Log holds the arguments of each command that passed. The label create
	// command is "label create NAME".
	Log [][]string `json:"log"`
}

// stubTask is a task of the stub of aven.
type stubTask struct {
	// Hook is a shell command that runs before the stub shows the task. It
	// stands in for a change that another session makes while a command asks
	// aven about a task.
	Hook string `json:"hook"`

	Title       string `json:"title"`
	Project     string `json:"project"`
	Status      string `json:"status"`
	Priority    string `json:"priority"`
	Description string `json:"description"`

	// Epic is the ref of the epic that holds the task.
	Epic   string   `json:"epic"`
	Labels []string `json:"labels"`
	Notes  []string `json:"notes"`

	// DependsOn holds the refs of the blockers of the task, open or not.
	DependsOn []string `json:"depends_on"`
	Deleted   bool     `json:"deleted"`
	IsEpic    bool     `json:"is_epic"`
}

// stubError is the error that ends a stub.
type stubError string

// Error implements error.
func (e stubError) Error() string { return string(e) }

// must ends a stub when an operation on its own files fails.
func must(err error) {
	if err != nil {
		panic(err)
	}
}

// avenStub answers the aven commands that the program runs. Two commands of
// a test can run at the same time, so the stub locks its database.
func avenStub(args []string) error {
	file := os.Getenv(avenDBEnv)

	// The hook can run a command of the program that asks aven, so it runs
	// before the stub takes the lock.
	if len(args) > 1 && args[0] == "show" {
		if t := readDB(file).Tasks[args[1]]; t != nil && t.Hook != "" {
			out, err := exec.Command("/bin/sh", "-c", t.Hook).CombinedOutput() //nolint:noctx // a command of the test
			if err != nil {
				return stubError("the hook failed: " + string(out))
			}
		}
	}

	unlock, err := runs.Lock(file + ".lock")
	must(err)

	defer unlock()

	db := readDB(file)

	if db.Fail[args[0]] || (len(args) > 1 && db.Fail[args[0]+" "+args[1]]) {
		return stubError("Error: the database is locked")
	}

	err = db.run(args)
	if err != nil {
		return err
	}

	db.Log = append(db.Log, args)

	data, err := json.Marshal(db)
	must(err)
	must(runs.WriteFile(file, string(data)))

	return nil
}

// readDB returns the database of a file.
func readDB(file string) *avenDB {
	data, err := os.ReadFile(file)
	must(err)

	var db avenDB

	must(json.Unmarshal(data, &db))

	return &db
}

// task returns a task, with a default for each empty field.
func (db *avenDB) task(ref string) (*stubTask, error) {
	if strings.HasPrefix(ref, "NOPE") {
		return nil, stubError("Error: error unknown-ref input=" + ref)
	}

	t := db.Tasks[ref]
	if t == nil {
		t = &stubTask{}
	}

	for field, value := range map[*string]string{
		&t.Title: "t", &t.Project: "app", &t.Status: statusTodo, &t.Priority: noneSet,
	} {
		if *field == "" {
			*field = value
		}
	}

	return t, nil
}

// row returns a task as aven list and aven show print it.
func (db *avenDB) row(ref string) (map[string]any, error) {
	t, err := db.task(ref)
	if err != nil {
		return nil, err
	}

	var parent any

	if t.Epic != "" {
		epic, err := db.task(t.Epic)
		must(err)

		parent = map[string]any{"ref": t.Epic, "open": slices.Contains(openStatuses, epic.Status) && !epic.Deleted}
	}

	return map[string]any{
		"ref": ref, "title": t.Title, "project": t.Project, "status": t.Status, "priority": t.Priority,
		"labels": append([]string{}, t.Labels...), "deleted": t.Deleted, "is_epic": t.IsEpic, "epic_parent": parent,
	}, nil
}

// change edits a task that the database might not hold yet.
func (db *avenDB) change(ref string, edit func(t *stubTask)) error {
	t, err := db.task(ref)
	if err == nil {
		edit(t)

		db.Tasks[ref] = t
	}

	return err
}

func (db *avenDB) run(args []string) error {
	switch strings.Join(args[:min(2, len(args))], " ") {
	case "dep list":
		return db.dependencies(args[2])
	case "label list":
		return printStub(append([]string{}, db.Labels...))
	case "label create":
		db.Labels = append(db.Labels, args[2])

		return nil

	case "epic add":
		return db.change(args[2], func(t *stubTask) { t.Epic = args[3] })
	case "related add":
		return nil
	}

	switch args[0] {
	// The stub ignores the filters and the flags of the list command. The
	// log holds them.
	case "list":
		rows := []any{}

		for _, ref := range slices.Sorted(maps.Keys(db.Tasks)) {
			row, err := db.row(ref)
			must(err)

			rows = append(rows, row)
		}

		return printStub(rows)

	case "show":
		row, err := db.row(args[1])
		if err != nil {
			return err
		}

		return printStub(row)

	case "context":
		fmt.Println("context of " + args[1])

		return nil

	case "edit":
		return db.change(args[1], func(t *stubTask) { t.Status = args[3] })
	case "note":
		if args[2] != "--stdin" {
			return stubError("Error: the stub reads a note from --stdin")
		}

		text, err := io.ReadAll(os.Stdin)
		must(err)

		return db.change(args[1], func(t *stubTask) { t.Notes = append(t.Notes, string(text)) })

	case "add":
		return db.add(args)
	default:
		return stubError("the stub does not know the command " + strings.Join(args, " "))
	}
}

// printStub prints a value as JSON.
func printStub(value any) error {
	text, err := runs.Encode(value, "")
	must(err)
	fmt.Println(text)

	return nil
}

func (db *avenDB) dependencies(ref string) error {
	t, err := db.task(ref)
	if err != nil {
		return err
	}

	rows := []any{}

	for _, ref := range t.DependsOn {
		// A test can name a blocker that the stub does not know.
		blocker := db.Tasks[ref]
		open := blocker == nil || blocker.Status == "" || slices.Contains(openStatuses, blocker.Status)
		rows = append(rows, map[string]any{"ref": ref, "unresolved": open})
	}

	return printStub(map[string]any{"depends_on": rows, "blocks": []any{}})
}

// add creates a task. The refs count up from APP-N001.
func (db *avenDB) add(args []string) error {
	// The stub takes the title only after two hyphens, so a test fails when
	// the program passes a title that aven can read as an option.
	n := slices.Index(args, "--")
	if n < 0 {
		return stubError("the title does not follow --")
	}

	text, err := io.ReadAll(os.Stdin)
	must(err)

	t := &stubTask{Title: args[n+1], Description: string(text), Status: "inbox"}

	for n, arg := range args[:n] {
		switch arg {
		case "--project":
			t.Project = args[n+1]
		case "--status":
			t.Status = args[n+1]
		case "--label":
			t.Labels = append(t.Labels, args[n+1])
		}
	}

	made := 1
	for ref := range db.Tasks {
		if strings.HasPrefix(ref, "APP-N") {
			made++
		}
	}

	ref := fmt.Sprintf("APP-N%03d", made)
	db.Tasks[ref] = t

	fmt.Printf("created %s ref=%s project=%s status=inbox\n", ref, strings.TrimPrefix(ref, "APP-"), t.Project)

	return nil
}

// gitStub answers the git commands of a test whose behavior does not depend
// on git. The main checkout is a directory with the branch main and without
// a change. A clone is a directory with a HEAD file, and a worktree is a
// directory. The stub-refs directory of a clone holds one file per branch,
// with the count of its commits that main lacks.
func gitStub(args []string) error {
	dir, err := os.Getwd()
	must(err)

	branch := func(name string) string { return filepath.Join(dir, "stub-refs", url.PathEscape(name)) }
	last := args[len(args)-1]

	switch strings.Join(args[:min(2, len(args))], " ") {
	case "worktree list":
		fmt.Printf("worktree %s\nHEAD 0\nbranch refs/heads/main\n", dir)

		return nil

	case "branch --show-current":
		fmt.Println("main")

		return nil

	case "status --porcelain", "remote remove", "fetch -q":
		return nil
	case "config --get":
		return stubError("no value")
	case "rev-parse -q":
		_, err = os.Stat(branch(strings.TrimPrefix(last, headRefs)))
		if last == headRefs+"main" {
			return nil
		}

		return err //nolint:wrapcheck // the error of a stub

	case "clone -q":
		must(os.MkdirAll(filepath.Join(last, "stub-refs"), 0o755))

		return os.WriteFile(filepath.Join(last, "HEAD"), nil, 0o644) //nolint:wrapcheck // the error of a stub

	case "worktree add":
		must(os.MkdirAll(args[3], 0o755))

		if args[4] == "-b" {
			must(os.WriteFile(branch(args[5]), []byte("0"), 0o644))
		}

		return nil

	case "worktree remove":
		return os.RemoveAll(last) //nolint:wrapcheck // the error of a stub
	case "branch -q":
		return os.Remove(branch(last)) //nolint:wrapcheck // the error of a stub
	case "rev-list --count":
		_, name, _ := strings.Cut(last, "..")

		data, err := os.ReadFile(branch(name))
		if err != nil {
			return err //nolint:wrapcheck // the error of a stub
		}

		fmt.Println(string(data))

		return nil
	}

	return stubError("the stub does not know git " + strings.Join(args, " "))
}

// stubCommit adds one commit to a branch of a clone of [gitStub].
func stubCommit(clone, name string) error {
	file := filepath.Join(clone, "stub-refs", url.PathEscape(name))

	data, err := os.ReadFile(file)
	if err != nil {
		return err //nolint:wrapcheck // the error of a stub
	}

	n, err := strconv.Atoi(string(data))
	if err != nil {
		return err //nolint:wrapcheck // the error of a stub
	}

	return os.WriteFile(file, fmt.Append(nil, n+1), 0o644) //nolint:wrapcheck // the error of a stub
}

// has reports whether a path exists.
func has(path ...string) bool {
	_, err := os.Lstat(filepath.Join(path...))

	return !errors.Is(err, fs.ErrNotExist)
}
