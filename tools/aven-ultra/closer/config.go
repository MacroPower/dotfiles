package closer

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/cli"
)

// configOptions holds the flags of the config command. A flag that the
// command line omits leaves its value as it is.
type configOptions struct {
	filters *filterChange
	repos   *repoChange
	models  *cli.Models

	// set holds the function that sets the value of each flag, by the name
	// of the flag.
	set map[string]func(cfg *config)

	percents *floorPercents
	disks    *[]string
	noDisks  *[]string
}

// config changes the config of the run and prints it. A change applies to
// the commands that start after it.
func (r *run) config(options *configOptions, given []string) error {
	err := options.filters.check(r)
	if err != nil {
		return err
	}

	var unchecked []string

	err = r.change(func() error {
		cfg := &r.st.Config

		cfg.Filters, err = options.filters.apply(cfg.Filters)
		if err != nil {
			return err
		}

		unchecked, err = options.repos.apply(r, r.st)
		if err != nil {
			return err
		}

		err = options.changeDisks(cfg)
		if err != nil {
			return err
		}

		options.models.Apply(cfg.Models)

		for _, name := range given {
			if set := options.set[name]; set != nil {
				set(cfg)
			}
		}

		return nil
	})
	if err != nil {
		return err
	}

	for _, text := range unchecked {
		r.out.Errorf("%s", text)
	}

	return r.printJSON(&r.st.Config)
}

// changeDisks changes the disk paths and the percent floors.
func (o *configOptions) changeDisks(cfg *config) error {
	paths := cfg.diskPaths()
	if absent := without(*o.noDisks, paths); len(absent) > 0 {
		return fmt.Errorf(
			"no disk path %s. The disk paths are %s", strings.Join(absent, " "), strings.Join(paths, " "),
		)
	}

	cfg.DiskFloorPercent = o.percents.apply(cfg.DiskFloorPercent)
	cfg.DiskPaths = without(
		unique(slices.Concat(paths, *o.disks, slices.Sorted(maps.Keys(cfg.DiskFloorPercent)))),
		*o.noDisks,
	)

	for _, path := range *o.noDisks {
		delete(cfg.DiskFloorPercent, path)
	}

	return nil
}

// without returns the values that dropped does not hold. The result is
// never nil, so an empty list differs from a missing one in the state.
func without(values, dropped []string) []string {
	found := []string{}

	for _, value := range values {
		if !slices.Contains(dropped, value) {
			found = append(found, value)
		}
	}

	return found
}
