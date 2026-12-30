package closer

import (
	"errors"
	"flag"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
)

const (
	limitHelp  = "run `N` tasks at the same time"
	roundsHelp = "give each task `N` review rounds before its final cycle"
	checkHelp  = "the full check `CMD` of the project, which each landing runs in the worktree of the task"

	stepTimeoutHelp = "a landing stops its check, and each attempt of its commit, when the step runs longer than" +
		" `SECONDS`. Give more than the time that the slowest step of a healthy landing takes"
	memoryHelp = "a landing starts its check and its commit only when `N` percent of the memory that the commands of every" +
		" session share is free. It waits for that memory, and 0 turns the wait off"
	floorHelp = "a watched file system is low when fewer than `N` GB of it are free"

	percentHelp = "the file system that holds PATH in `PATH=N` is low when less than N percent of it is free, and the" +
		" other file systems keep their floors. Give a PATH on the file system of a build cache, and give an N of more" +
		" than the share of the disk that the cache keeps free. An N of more than 0 adds PATH to the disk paths"
	diskPathHelp = "also watch the file system that holds `PATH`, such as the directory of a build cache"
)

var (
	errSeconds  = errors.New("give a finite number of seconds greater than 0")
	errPercent  = errors.New("give a percent between 0 and 100, inclusive")
	errRepoName = errors.New("give the name of a directory in the repos directory. The name opens with a letter or a" +
		" digit, and it holds only letters, digits, dots, hyphens, and underscores")

	// repoName matches the name of another repository of a run, which is
	// the name of its directory in the repos directory. The name opens with
	// a letter or a digit, so it names neither the repos directory nor its
	// parent.
	repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// checkText checks that the value of a flag holds a text. what names the
// value.
func checkText(text, what string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("give " + what)
	}

	return nil
}

// checkRepoName checks the name of another repository.
func checkRepoName(name string) error {
	if !repoName.MatchString(name) {
		return errRepoName
	}

	return nil
}

// checkTarget checks the value of the --target flag.
func checkTarget(text string) error {
	kind, named, found := strings.Cut(text, ":")
	if text == "" || (kind == targetPR && found && named == "") {
		return fmt.Errorf("give a branch, %s, or %s:BRANCH", targetPR, targetPR)
	}

	return nil
}

// secondsFlag adds a flag that takes a time span in seconds.
func secondsFlag(fs *flag.FlagSet, name string, fallback float64, help string) *float64 {
	value := fallback

	fs.Func(name, help, func(text string) error {
		seconds, err := strconv.ParseFloat(text, 64)
		if err != nil || !(seconds > 0) || math.IsInf(seconds, 1) {
			return errSeconds
		}

		value = seconds

		return nil
	})

	return &value
}

// parsePercent returns the percent that a flag gives.
func parsePercent(text string) (float64, error) {
	percent, err := strconv.ParseFloat(text, 64)
	if err != nil || !(percent >= 0 && percent <= 100) {
		return 0, errPercent
	}

	return percent, nil
}

// percentFlag adds a flag that takes a percent.
func percentFlag(fs *flag.FlagSet, name string, fallback float64, help string) *float64 {
	value := fallback

	fs.Func(name, help, func(text string) error {
		var err error

		value, err = parsePercent(text)

		return err
	})

	return &value
}

// listFlag adds a flag that repeats. The parse function checks each value
// and returns it as the command uses it.
func listFlag(fs *flag.FlagSet, name, help string, parse func(text string) (string, error)) *[]string {
	values := []string{}

	fs.Func(name, help, func(text string) error {
		if parse != nil {
			var err error

			text, err = parse(text)
			if err != nil {
				return err
			}
		}

		values = append(values, text)

		return nil
	})

	return &values
}

// absolutePath returns the absolute path of a flag.
func absolutePath(text string) (string, error) {
	path, err := filepath.Abs(text)
	if err != nil {
		return "", fmt.Errorf("finding the path: %w", err)
	}

	return path, nil
}

// diskPath returns the absolute path of a --disk-path flag, which must
// exist.
func diskPath(text string) (string, error) {
	path, err := absolutePath(text)
	if err == nil && !exists(path) {
		err = fmt.Errorf("the path %s does not exist", path)
	}

	return path, err
}

// floorPercents is a flag that sets the percent floors of disk paths. Its
// last value for a path applies.
type floorPercents []pathPercent

type pathPercent struct {
	path    string
	percent float64
}

// String implements [flag.Value].
func (p *floorPercents) String() string {
	return ""
}

// Set implements [flag.Value]. The last equals sign of the text ends the
// path.
func (p *floorPercents) Set(text string) error {
	n := strings.LastIndexByte(text, '=')
	if n < 1 {
		return errors.New("give PATH=N, such as /var/lib/docker=25")
	}

	path, err := diskPath(text[:n])
	if err != nil {
		return err
	}

	percent, err := parsePercent(text[n+1:])
	if err != nil {
		return err
	}

	*p = append(*p, pathPercent{path: path, percent: percent})

	return nil
}

// apply returns the percent floors after the flags. A flag with 0 percent
// removes the floor of its path.
func (p *floorPercents) apply(held map[string]float64) map[string]float64 {
	floors := maps.Clone(held)
	if floors == nil {
		floors = map[string]float64{}
	}

	for _, set := range *p {
		if set.percent == 0 {
			delete(floors, set.path)
		} else {
			floors[set.path] = set.percent
		}
	}

	return floors
}

// filterFlags adds the queue filter flags of init and config. With clearable,
// config also gets the --any flag of each dimension.
func filterFlags(fs *flag.FlagSet, clearable bool) *filterChange {
	change := &filterChange{set: map[string]*filter{}, clear: map[string]*bool{}}

	for _, dim := range dimensions {
		f := &filter{}
		change.set[dim] = f

		name, values := strings.ToUpper(dim), dimValues[dim]

		check := func(text string) error {
			switch {
			case values != nil:
				return cli.CheckChoice(text, values) //nolint:wrapcheck // the error is a message for the caller
			case dim == dimEpic:
				return checkText(text, "the ref of an epic")
			default:
				return checkText(text, "the name of a label")
			}
		}

		add := func(to *[]string) func(string) error {
			return func(text string) error {
				*to = append(*to, text)

				return check(text)
			}
		}

		only := "the queue holds only the tasks that carry the " + dim + " `" + name + "` of one of the --" + dim + " flags"
		skip := "the queue leaves out each task that carries the " + dim + " `" + name + "`"

		if dim == dimEpic {
			only = "the queue holds only the children of the epics `EPIC` of the --epic flags"
			skip = "the queue leaves out each child of the epic `EPIC`"
		}

		if values != nil {
			only += fmt.Sprintf(". %s is one of %s", name, strings.Join(values, ", "))
		}

		if dim == dimPriority {
			only += ", from low to high"

			fs.Func("min-priority", "the queue holds only the tasks of `PRIORITY` or higher", func(text string) error {
				f.Min = text

				return check(text)
			})
		}

		fs.Func(dim, only, add(&f.Only))
		fs.Func("skip-"+dim, skip, add(&f.Skip))

		if clearable {
			change.clear[dim] = fs.Bool("any-"+dim, false, fmt.Sprintf(
				"remove the %s filters of the run. The other %s flags of config replace every %s filter of the run",
				dim, dim, dim,
			))
		}
	}

	return change
}

// repoFlags adds the flags of the other repositories to init and config.
// With changes, config also gets the --no-repo flag.
func repoFlags(fs *flag.FlagSet, command string, changes bool) *repoChange {
	change := &repoChange{command: command}

	fs.Func(
		"repo",
		"the run also changes the repository NAME of `NAME=BASE`, which is a directory of the repos directory"+
			" that "+reposDir+" names, and each task of that repository starts from its branch BASE. Only a run with the"+
			" target "+targetPR+" or "+targetPR+":BRANCH takes another repository",
		func(text string) error {
			name, base, _ := strings.Cut(text, "=")

			base = strings.TrimSpace(base)
			if base == "" {
				return errors.New("give NAME=BASE, such as x=main")
			}

			change.add = append(change.add, [2]string{name, base})

			return checkRepoName(name)
		},
	)

	checked := "the full check CMD of the repository NAME in `NAME=CMD`, which each landing runs in the worktree of the" +
		" task there"
	if changes {
		checked += ". An empty CMD removes the check"

		fs.Func(
			"no-repo",
			"remove the repository `NAME`, which no unfinished or noted task changes",
			func(text string) error {
				change.drop = append(change.drop, text)

				return checkRepoName(text)
			},
		)
	}

	fs.Func("repo-check", checked, func(text string) error {
		name, check, found := strings.Cut(text, "=")
		if !found {
			return errors.New("give NAME=CMD, such as x='make check'")
		}

		change.check = append(change.check, [2]string{name, check})

		return checkRepoName(name)
	})

	return change
}

// repoFlag adds the --repo flag of the opened and merged commands.
func repoFlag(fs *flag.FlagSet, help string) *string {
	name := ""

	fs.Func("repo", help, func(text string) error {
		name = text

		return checkRepoName(text)
	})

	return &name
}

// setupInit adds the flags of the init command.
func setupInit(fs *flag.FlagSet) func(*run, []string) error {
	options := &initOptions{filters: filterFlags(fs, false), repos: repoFlags(fs, "init", false)}
	cfg := &options.cfg

	var percents floorPercents

	fs.StringVar(
		&options.want,
		"run",
		"",
		"the directory of the new run. When `DIR` holds an earlier run, the run takes"+
			" the next free directory beside it, such as DIR-2",
	)

	cfg.Target = defaultTarget

	fs.Func("target", "where the tasks of the run land. A branch makes each landing squash its task into one commit on"+
		" that branch, which the main checkout must have checked out. The `TARGET` "+targetPR+" makes each landing propose"+
		" its task as a pull request against "+defaultTarget+", and "+targetPR+":BRANCH as a pull request against BRANCH."+
		" The default is "+defaultTarget, func(text string) error {
		cfg.Target = text

		return checkTarget(text)
	})
	fs.IntVar(&cfg.Limit, "limit", defaultLimit, fmt.Sprintf("%s. The default is %d", limitHelp, defaultLimit))
	fs.IntVar(&cfg.Rounds, "rounds", defaultRounds, fmt.Sprintf("%s. The default is %d", roundsHelp, defaultRounds))

	options.models = cli.Model(fs, roles)
	fs.StringVar(&cfg.Check, "check", "", checkHelp)
	fs.StringVar(&cfg.Health, "health", "", "a fast command `CMD` that fails when a service of the check or a hook is"+
		" down")

	timeout := secondsFlag(fs, "step-timeout", defaultStepTimeout, fmt.Sprintf(
		"%s. The default is %d", stepTimeoutHelp, defaultStepTimeout))
	memoryFloor := percentFlag(fs, "memory-floor-percent", defaultMemoryFloor, fmt.Sprintf(
		"%s. The default is %d", memoryHelp, defaultMemoryFloor))
	fs.Float64Var(&cfg.DiskFloorGB, "disk-floor-gb", defaultDiskFloor, fmt.Sprintf(
		"%s. The default is %d", floorHelp, defaultDiskFloor))
	fs.Var(&percents, "disk-floor-percent", percentHelp)

	paths := listFlag(fs, "disk-path", diskPathHelp, diskPath)
	fs.BoolVar(&options.force, "force", false, "start an empty run in place of a run that this session continues or"+
		" whose unfinished tasks init moves, and take the --run directory when it holds the tasks directory of an earlier"+
		" run and no state.json")

	return func(r *run, _ []string) error {
		cfg.StepTimeout, cfg.MemoryFloorPercent = *timeout, *memoryFloor
		cfg.DiskFloorPercent = percents.apply(nil)
		cfg.DiskPaths = unique(slices.Concat(
			defaultDiskPaths(r.repo), *paths, slices.Sorted(maps.Keys(cfg.DiskFloorPercent)),
		))

		return r.init(options)
	}
}

// setupConfig adds the flags of the config command.
func setupConfig(fs *flag.FlagSet) func(*run, []string) error {
	limit, rounds := fs.Int("limit", 0, limitHelp), fs.Int("rounds", 0, roundsHelp)
	check := fs.String("check", "", checkHelp+". An empty command removes the check")
	health := fs.String(
		"health",
		"",
		"a fast command `CMD` that fails when a service of the check or a hook is down. An"+
			" empty command removes the health command",
	)
	timeout := secondsFlag(fs, "step-timeout", 0, stepTimeoutHelp)
	memoryFloor := percentFlag(fs, "memory-floor-percent", 0, memoryHelp)
	floor := fs.Float64("disk-floor-gb", 0, floorHelp)

	options := &configOptions{
		filters: filterFlags(fs, true), repos: repoFlags(fs, "config", true), models: cli.Model(fs, roles),
		percents: &floorPercents{},
		disks:    listFlag(fs, "disk-path", diskPathHelp, diskPath),
		noDisks: listFlag(fs, "no-disk-path", "remove `PATH` and its percent floor from the disk paths. The run still"+
			" watches the file system of PATH while another disk path sits on it", absolutePath),
		set: map[string]func(cfg *config){
			"limit":         func(cfg *config) { cfg.Limit = *limit },
			"rounds":        func(cfg *config) { cfg.Rounds = *rounds },
			"check":         func(cfg *config) { cfg.Check = *check },
			"health":        func(cfg *config) { cfg.Health = *health },
			"step-timeout":  func(cfg *config) { cfg.StepTimeout = *timeout },
			"disk-floor-gb": func(cfg *config) { cfg.DiskFloorGB = *floor },

			"memory-floor-percent": func(cfg *config) { cfg.MemoryFloorPercent = *memoryFloor },
		},
	}

	fs.Var(options.percents, "disk-floor-percent", percentHelp+". An N of 0 removes the percent floor of PATH")

	return onRun(func(r *run, _ []string) error {
		var given []string

		fs.Visit(func(f *flag.Flag) { given = append(given, f.Name) })

		return r.config(options, given)
	})
}

// setupLeftover adds the flags of the leftover command.
func setupLeftover(fs *flag.FlagSet) func(*run, []string) error {
	given := map[string]string{}

	fs.Func(
		"pr",
		"the state of the pull request of the branch that a landing of an earlier run proposed, as `[NAME=]STATE`."+
			" STATE is one of "+strings.Join(prStates, ", ")+". The command requires one flag for each such branch, so read"+
			" each pull request first. NAME names another repository of the branch, and a flag without NAME stands for the"+
			" repository of the run. Pass none for a branch without a pull request, and open only when the user asks you to"+
			" keep the pull request open. With merged, the command deletes the branch when the base branch holds its change."+
			" When every pull request of the task merged, the command sets the aven task to done and sets the task to closed",
		func(text string) error {
			name, state := "", text

			if n := strings.LastIndexByte(text, '='); n >= 0 {
				name, state = text[:n], text[n+1:]

				err := checkRepoName(name)
				if err != nil {
					return err
				}
			}

			given[name] = state

			err := cli.CheckChoice(state, prStates)
			if err != nil {
				return fmt.Errorf("give STATE or NAME=STATE. STATE is %w", err)
			}

			return nil
		},
	)

	return onRun(func(r *run, args []string) error {
		return r.change(func() error { return r.leftover(args[0], given) })
	})
}

// setupLand adds the flags of the land command.
func setupLand(fs *flag.FlagSet) func(*run, []string) error {
	next := fs.Bool("next", false, "after the result OK or PR, run next and print its list of agents")

	return onRun(func(r *run, args []string) error { return r.land(args[0], *next) })
}

// setupOpened adds the flags of the opened command.
func setupOpened(fs *flag.FlagSet) func(*run, []string) error {
	repo := repoFlag(fs, "the pull request is in the other repository `NAME`, as the REPO line of the landing names it")

	return onRun(func(r *run, args []string) error { return r.opened(args[0], args[1], *repo) })
}

// setupMerged adds the flags of the merged command.
func setupMerged(fs *flag.FlagSet) func(*run, []string) error {
	force := fs.Bool(
		"force",
		false,
		"record the merge although the base branch lacks the change of the task branch, such"+
			" as for a pull request that gained commits after the push",
	)
	repo := repoFlag(
		fs,
		"the pull request merged in the other repository `NAME`. The command takes the pull request of the"+
			" repository of the run only after the pull request of each other repository merged. With this flag, it also takes"+
			" an approved task, and it keeps that task approved",
	)

	return onRun(func(r *run, args []string) error { return r.merged(args[0], *repo, *force) })
}
