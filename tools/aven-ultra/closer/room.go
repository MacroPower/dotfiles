package closer

import (
	"fmt"
	"time"

	"go.jacobcolvin.com/dotfiles/tools/aven-ultra/memory"
)

// maxPressure is the percent of the last minute in which the commands of
// the slice can wait for memory while a landing starts its next step.
const maxPressure = 5

var (
	// memoryWait is how long a landing waits for memory at most, and
	// memoryPoll is the time between two measurements. The tests shorten
	// both.
	memoryWait = 30 * time.Minute
	memoryPoll = 10 * time.Second

	// memoryRoot is the root of the files that show the memory. The tests
	// name a directory of their own.
	memoryRoot = "/"
)

// memoryShortage returns why the memory of a slice does not have room for a
// step, or an empty text. floor is the percent of the limit that must be
// free.
//
// The memory that is free does not show each shortage. When commands start
// to fill the slice, they wait for the kernel to drop the file cache. So the
// function also reads the pressure.
func memoryShortage(u memory.Usage, floor float64) string {
	limit, free := float64(u.Limit)/gigabyte, float64(u.Free())/gigabyte
	least := limit * floor / 100

	if free >= least && u.Pressure < maxPressure {
		return ""
	}

	return fmt.Sprintf(
		"%s has %.1f GB of memory free of %.1f GB, and its commands waited for memory in %.0f%% of the last minute. A landing"+
			" requires %.1f GB of free memory, and less than %d%% of the last minute",
		u.Slice,
		free,
		limit,
		u.Pressure,
		least,
		maxPressure,
	)
}

// awaitMemory waits until the slice that the commands of every session
// share has room for the next step of the landing. The commands of other
// sessions can fill the slice, and a step then stalls until the step
// timeout stops it.
//
// The landing prints a WAIT line at once, so that its caller does not take
// the wait for a landing that hangs. When the memory remains short for
// [memoryWait], the landing ends with LOWMEMORY.
//
// A host without such a slice does not make the landing wait. Neither does
// a slice that the program cannot measure.
func (l *landing) awaitMemory() error {
	floor := l.cfg.MemoryFloorPercent
	if floor == 0 {
		return nil
	}

	began := time.Now()

	for waits := false; ; time.Sleep(memoryPoll) {
		usage, found, err := memory.Measure(memoryRoot)
		if err != nil {
			l.printf("the landing does not wait for memory, because it cannot measure the memory: %v", err)
		}

		short := ""
		if found {
			short = memoryShortage(usage, floor)
		}

		waited := time.Since(began)

		switch {
		case short == "" && waits:
			l.printf("the landing waited %s for memory", span(waited.Seconds()))

			return l.flush()

		case short == "":
			return nil
		case waited >= memoryWait:
			// The first wait runs before the landing reads the repositories
			// of the task, so the result does not name a repository.
			return l.fail(codeLowMemory, short, &facts{reference: l.skill.Reference, ref: l.ref, next: l.next})
		case !waits:
			waits = true

			l.printf("WAIT %s. The landing waits up to %s for memory.", short, span(memoryWait.Seconds()))

			err = l.flush()
			if err != nil {
				return err
			}
		}
	}
}
