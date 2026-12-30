package closer

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/runs"
)

const (
	// defaultTarget is the target that a run takes when init names none.
	defaultTarget = "main"

	// targetPR is the target of a run whose landings propose pull requests.
	// The target pr:BRANCH names the base branch of the pull requests, and
	// the target pr alone stands for pr:main.
	targetPR = "pr"

	// reposDir is the environment variable that names the directory that
	// holds the repositories of the host. home/claude.nix sets it to
	// dotfiles.reposDir. Each --repo flag names another repository by its
	// directory there.
	reposDir = "DOTFILES_REPOS_DIR"

	// maxListed is the most lines of a list that an error prints.
	maxListed = 20

	// restoreHelp says how the caller gives a main checkout its earlier path
	// again. Git resolves the links of a path, so a link at the earlier path
	// gives the new path again.
	restoreHelp = "To restore a main checkout, move it back, or set " + reposDir + " to the directory that holds it at" +
		" that path. A symlink at that path does not restore it"
)

// baseOf returns the base branch of a target, and it reports whether the
// landings of the target propose pull requests.
func baseOf(target string) (string, bool) {
	kind, named, _ := strings.Cut(target, ":")
	if kind != targetPR {
		return target, false
	}

	if named == "" {
		named = defaultTarget
	}

	return named, true
}

// proposes reports whether each landing of the run proposes a pull
// request.
func (c *config) proposes() bool {
	_, pr := baseOf(c.Target)

	return pr
}

// taskBranch returns the branch on which a task starts.
func taskBranch(ref string) string {
	return taskPrefix + ref
}

// messageName returns the file of a task directory that holds the message
// of one repository. The name is empty for the repository of the run.
func messageName(name string) string {
	if name == "" {
		return "msg.txt"
	}

	return "msg-" + name + ".txt"
}

// place is one repository of a task.
type place struct {
	// record is the part of the task that records the branch, the pull
	// request, and the push there.
	record *proposalRecord

	// other is the entry of the repository in the task. It is nil for the
	// repository of the run.
	other *taskRepo

	// name is empty for the repository of the run.
	name string

	// clone is the work clone, and main is the main checkout.
	clone string
	main  string
	base  string

	worktree string
	branch   string

	// message is the file that holds the message of the repository.
	message string
	check   string

	// head is the name that a landing gives the branch.
	head string

	// own says whether the branch held a change of its own before a landing
	// merged the base branch into it.
	own bool
}

// proposed reports whether a landing proposed the task there.
func (p *place) proposed() bool {
	return p.record.Branch != ""
}

// in returns the words that name the clone of another repository, for a
// line about a branch.
func (p *place) in() string {
	if p.name == "" {
		return ""
	}

	return " in " + p.clone
}

// commits returns how many commits the branch of the task holds that its
// base branch lacks. A branch that does not exist holds none.
func (p *place) commits() (int, error) {
	found, err := branchExists(p.clone, p.branch)
	if err != nil || !found {
		return 0, err
	}

	return ahead(p.clone, p.base, p.branch)
}

// places returns the repositories of a task whose change has not merged.
// The first entry is the repository of the run. The entries of the other
// repositories follow in the order of their names. The function leaves out
// each other repository whose pull request merged, because its base branch
// holds the change. It creates and syncs each work clone, as [run.clone]
// says.
func (r *run) places(t *task, ref string) ([]*place, error) {
	return r.placesOf(&r.st.Config, t, ref)
}

// placesOf returns the repositories of a task as [run.places] does, with
// the base branches and the checks of the given config.
func (r *run) placesOf(cfg *config, t *task, ref string) ([]*place, error) {
	found := []*place{{main: r.repo, base: cfg.Base, check: cfg.Check, record: &t.proposalRecord}}

	for _, name := range slices.Sorted(maps.Keys(t.Repos)) {
		entry := t.Repos[name]
		if entry.Merged != "" {
			continue
		}

		held, ok := cfg.Repos[name]
		if !ok {
			return nil, fmt.Errorf(
				"%s changes the repository %s, which the run does not hold. Add it with config --repo %s=BASE",
				ref, name, name,
			)
		}

		found = append(found, &place{
			name:   name,
			main:   held.Path,
			base:   held.Base,
			check:  held.Check,
			record: &entry.proposalRecord,
			other:  entry,
		})
	}

	for _, p := range found {
		var err error

		p.clone, err = r.clone(p.main, p.base)
		if err != nil {
			return nil, err
		}

		p.worktree = r.workTree(p.main, ref)
		p.message = filepath.Join(r.taskDir(ref), messageName(p.name))
		p.branch = cmp.Or(p.record.Branch, taskBranch(ref))
	}

	return found, nil
}

// moveRefusal returns why init keeps the unfinished tasks of a run from a
// run with another target, or an empty text.
//
// Each unfinished task starts from the base branch of its run, and each
// proposed task has an open pull request. So init moves the tasks only to a
// run with the same base branch. It also moves them only when the landings
// of both runs propose pull requests, or the landings of both runs commit.
func (c *config) moveRefusal(target string) string {
	base, pr := baseOf(target)

	switch {
	case c.Base != base:
		return fmt.Sprintf(
			"each of them starts from its base branch %s. The base branch of the target %s is %s, and the landing of"+
				" such a task carries the commits of %s to %s", c.Base, target, base, c.Base, base,
		)

	case c.proposes() && !pr:
		return fmt.Sprintf(
			"each landing of that run proposes its task as a pull request. Each landing of the target %s commits its"+
				" task on %s instead, so the pull request of a proposed task stays open beside the commit",
			target, base,
		)

	case pr && !c.proposes():
		return fmt.Sprintf(
			"each landing of that run commits its task on %s. Each landing of the target %s proposes its task as a"+
				" pull request instead", c.Base, target,
		)

	default:
		return ""
	}
}

// reposRefusal returns why init keeps the unfinished tasks of a run from a
// run with the given other repositories. The second text says what the
// caller does to move the tasks: change the flags of init, or restore the
// path of a main checkout. Both texts are empty when the tasks fit the new
// run.
//
// Each task that init moves keeps its worktrees and its branches in the
// other repositories that it changes, and each of them starts from the base
// branch of its repository. So the new run must hold each such repository
// with the same main checkout and the same base branch.
//
// The config can drop a repository after its pull requests merged, and a
// landed task that starts again still records that repository. No record
// then says from which base branch the task started there. So such a task
// moves only to a run that does not hold the repository either.
func (st *state) reposRefusal(repos map[string]*otherRepo) (string, string) {
	unfinished, noted := st.moving()

	// lacking maps each repository that the new run lacks, or holds with
	// another base branch, to its base branch in the earlier run. extra maps
	// each repository that only the new run holds to its entry there. moved
	// maps each repository whose main checkout has another path in the new
	// run to its entry in the earlier run.
	lacking := map[string]string{}
	extra := map[string]*otherRepo{}
	moved := map[string]*otherRepo{}

	for _, ref := range append(unfinished, noted...) {
		for name := range st.Tasks[ref].Repos {
			was, now := st.Config.Repos[name], repos[name]

			switch {
			case was == nil && now == nil:
			case was == nil:
				extra[name] = now
			case now == nil:
				lacking[name] = was.Base
			default:
				if was.Base != now.Base {
					lacking[name] = was.Base
				}

				if was.Path != now.Path {
					moved[name] = was
				}
			}
		}
	}

	var why, fix []string

	if len(lacking) > 0 {
		var flags []string

		for _, name := range slices.Sorted(maps.Keys(lacking)) {
			flags = append(flags, "--repo "+name+"="+lacking[name])
		}

		text := strings.Join(flags, " ")
		why = append(why, "the new run lacks the flags "+text)
		fix = append(fix, "pass "+text)
	}

	if len(extra) > 0 {
		names := slices.Sorted(maps.Keys(extra))

		// Init refuses a --repo-check flag without the --repo flag of its
		// repository, so the caller leaves out both.
		var flags []string

		for _, name := range names {
			flags = append(flags, "--repo "+name+"="+extra[name].Base)
			if extra[name].Check != "" {
				flags = append(flags, "--repo-check "+name+"=CMD")
			}
		}

		why = append(why, "the earlier run does not hold "+strings.Join(names, " "))
		fix = append(fix, "leave out "+strings.Join(flags, " "))
	}

	for _, name := range slices.Sorted(maps.Keys(moved)) {
		was := moved[name].Path
		why = append(why, fmt.Sprintf(
			"the earlier run holds the repository %s at %s, but the new run holds it at %s",
			name, was, repos[name].Path,
		))
		fix = append(fix, fmt.Sprintf("restore the main checkout of %s at %s", name, was))
	}

	if len(moved) > 0 {
		fix[len(fix)-1] += ". " + restoreHelp
	}

	return strings.Join(why, ", and "), strings.Join(fix, " and ")
}

// findRepo returns the main checkout of the repository that a --repo flag
// names, as git prints it. The flag names the directory of the repository
// in the repos directory of the host.
func (r *run) findRepo(name string) (string, error) {
	top := os.Getenv(reposDir)
	if top == "" {
		return "", fmt.Errorf(
			"the variable %s names no repos directory, so the command cannot find the repository %s. Set %s to the"+
				" directory that holds the repositories of this host", reposDir, name, reposDir,
		)
	}

	path := filepath.Join(top, name)
	if !isDir(path) {
		return "", fmt.Errorf(
			"the repos directory %s holds no directory %s. Each --repo flag names the directory of a repository there",
			top, name,
		)
	}

	main, err := runs.MainCheckout(path)

	var none *runs.NoRepoError

	switch {
	case errors.As(err, &none):
		return "", fmt.Errorf("%s is not a git repository:\n%s", path, strings.TrimSpace(none.Stderr))
	case err != nil:
		return "", err //nolint:wrapcheck // the error is a message for the caller
	case realPath(main) != realPath(path):
		return "", fmt.Errorf("%s is not the main checkout of its repository, which is %s", path, main)
	case realPath(main) == realPath(r.repo):
		return "", fmt.Errorf("%s holds the repository of the run, so it is no other repository", path)
	}

	return main, nil
}

// repoChange holds the values of the flags that change the other
// repositories of a run.
type repoChange struct {
	// command is the command that holds the flags.
	command string

	// add and check hold the name and the value of each --repo and
	// --repo-check flag.
	add   [][2]string
	check [][2]string
	drop  []string
}

// apply changes the other repositories of the config.
//
// Each --no-repo flag of config removes a repository that no unfinished or
// noted task names. Each --repo NAME=BASE flag adds the repository NAME of
// the repos directory with the base branch BASE. The flag changes a
// repository that the run holds only while no unfinished or noted task
// names it. Each such task starts from the base branch of the repository,
// and its branch lies in the work clone of the main checkout. Each
// --repo-check NAME=CMD flag sets the check of a repository, and an empty
// CMD removes it.
//
// Only a run whose landings propose pull requests takes another
// repository. A landing that commits cannot commit a task in two
// repositories at once. A change in the repository of the run can pin a
// commit of another repository, and only the merge of the pull request
// there gives that commit.
//
// The result holds one text per repository whose base branch the command
// did not compare with a remote branch.
func (c *repoChange) apply(r *run, st *state) ([]string, error) {
	cfg := &st.Config
	users := func(name string) string {
		var refs []string

		for _, ref := range slices.Sorted(maps.Keys(st.Tasks)) {
			t := st.Tasks[ref]
			if _, ok := t.Repos[name]; ok && !t.inState(settledStates...) {
				refs = append(refs, ref)
			}
		}

		return strings.Join(refs, " ")
	}

	for _, name := range c.drop {
		if _, ok := cfg.Repos[name]; !ok {
			held := cmp.Or(strings.Join(slices.Sorted(maps.Keys(cfg.Repos)), " "), noneSet)

			return nil, fmt.Errorf("the run holds no repository %s. It holds %s", name, held)
		}

		if held := users(name); held != "" {
			return nil, fmt.Errorf("the tasks %s change the repository %s, so the run keeps it", held, name)
		}

		delete(cfg.Repos, name)
	}

	if len(c.add) > 0 && !cfg.proposes() {
		return nil, fmt.Errorf(
			"a run with the target %s commits each task on %s, and it takes no other repository. A landing cannot commit"+
				" a task in two repositories at once, and a pin to a commit of another repository names the commit that"+
				" the merge of a pull request makes. Start the run with the target %s or %s:BRANCH to change other"+
				" repositories",
			cfg.Base,
			cfg.Base,
			targetPR,
			targetPR,
		)
	}

	var unchecked []string

	for _, flag := range c.add {
		name, base := flag[0], flag[1]

		path, err := r.findRepo(name)
		if err != nil {
			return nil, err
		}

		was := cfg.Repos[name]
		if was != nil {
			if why := was.changeRefusal(name, path, base, users(name)); why != "" {
				return nil, errors.New(why)
			}
		}

		text, err := c.checkBase(name, path, base)
		if err != nil {
			return nil, err
		}

		if text != "" {
			unchecked = append(unchecked, text)
		}

		added := &otherRepo{Path: path, Base: base}
		if was != nil {
			added.Check = was.Check
		}

		cfg.Repos[name] = added
	}

	for _, flag := range c.check {
		held, ok := cfg.Repos[flag[0]]
		if !ok {
			return nil, fmt.Errorf(
				"the run holds no repository %s, so --repo-check cannot set its check. Add it with --repo %s=BASE",
				flag[0], flag[0],
			)
		}

		held.Check = flag[1]
	}

	return unchecked, nil
}

// changeRefusal returns why the given tasks keep the entry of the
// repository name from another main checkout or another base branch. The
// text is empty when the entry already holds both values, or when no task
// changes the repository.
func (o *otherRepo) changeRefusal(name, path, base, tasks string) string {
	if tasks == "" {
		return ""
	}

	var why []string

	if o.Base != base {
		why = append(why, fmt.Sprintf(
			"the tasks %s start from the base branch %s of %s, so the run keeps that base branch", tasks, o.Base, name,
		))
	}

	if o.Path != path {
		why = append(why, fmt.Sprintf(
			"the run holds the repository %s of the tasks %s at %s, but the --repo flag finds it at %s. Restore the main"+
				" checkout of %s at %s. %s",
			name,
			tasks,
			o.Path,
			path,
			name,
			o.Path,
			restoreHelp,
		))
	}

	return strings.Join(why, ", and ")
}

// checkBase checks the base branch of another repository. A task of the
// repository starts from its local base branch. So the function refuses a
// branch that holds a commit that its upstream branch lacks, because the
// pull request then carries that commit. For a base branch that follows no
// remote branch, it returns a text that says so.
func (c *repoChange) checkBase(name, path, base string) (string, error) {
	found, err := branchExists(path, base)
	if err != nil {
		return "", err
	}

	if !found {
		return "", fmt.Errorf("the repository %s has no branch %s", path, base)
	}

	remote, commits, err := unpushed(path, base)
	if err != nil {
		return "", err
	}

	if remote == "" {
		return fmt.Sprintf(
			"%s did not compare %s of %s with a remote branch, because %s follows no remote branch. Each pull request in"+
				" %s carries the commits of the local branch %s that the remote lacks",
			c.command,
			base,
			path,
			base,
			name,
			base,
		), nil
	}

	if len(commits) > 0 {
		return "", fmt.Errorf(
			"each task of the repository %s starts from the local branch %s, which holds %s that its upstream branch %s"+
				" lacks, so each pull request carries them:\n%s\nPush %s there, or fetch %s when the remote holds those"+
				" commits already. Then run %s again",
			path,
			base,
			counted(len(commits), "commit"),
			remote,
			firstLines(commits),
			base,
			remote,
			c.command,
		)
	}

	return "", nil
}

// firstLines joins the first lines of a list.
func firstLines(lines []string) string {
	return strings.Join(lines[:min(len(lines), maxListed)], "\n")
}
