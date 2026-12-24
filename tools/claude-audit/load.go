package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.jacobcolvin.com/dotfiles/tools/claude-audit/store"
	"go.jacobcolvin.com/dotfiles/tools/claude-audit/transcript"
)

// batchSize is the number of records, or of finished files, at which a
// batch commits.
const batchSize = 1000

// readSize is the size of the read buffer. A first run reads many
// gigabytes, so a small buffer costs a noticeable time in system calls.
const readSize = 1 << 20

// stats counts what one run read.
type stats struct {
	files   int
	lines   int
	skipped int
}

// loader reads transcripts and commits their records in batches.
type loader struct {
	store   *store.Store
	reader  *bufio.Reader
	offsets map[string]int64
	batch   store.Batch
	stats   stats
}

func newLoader(st *store.Store, offsets map[string]int64) *loader {
	return &loader{
		store:   st,
		reader:  bufio.NewReaderSize(nil, readSize),
		offsets: offsets,
		batch:   newBatch(),
	}
}

// load reads the lines that earlier runs did not read from each
// transcript under projects, and writes their records to st.
func load(ctx context.Context, st *store.Store, projects string) (stats, error) {
	// The path of a transcript is its key in the database, so it must
	// not depend on the working directory.
	projects, err := filepath.Abs(projects)
	if err != nil {
		return stats{}, fmt.Errorf("resolving the projects directory: %w", err)
	}

	paths, err := transcripts(projects)
	if err != nil {
		return stats{}, err
	}

	offsets, err := st.Offsets(ctx)
	if err != nil {
		return stats{}, fmt.Errorf("loading the read positions: %w", err)
	}

	files, err := unread(projects, paths, offsets)
	if err != nil {
		return stats{}, err
	}

	l := newLoader(st, offsets)

	for _, file := range files {
		err := l.file(ctx, file.path, file.project)
		// Claude Code can delete a transcript during the run.
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return l.stats, err
		}
	}

	return l.stats, l.flush(ctx)
}

// transcripts returns the path of each transcript, relative to
// projects.
func transcripts(projects string) ([]string, error) {
	var paths []string

	err := fs.WalkDir(os.DirFS(projects), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			// Claude Code can delete a session directory during the walk.
			if path != "." && errors.Is(err, fs.ErrNotExist) {
				return nil
			}

			return err
		}

		if d.Type().IsRegular() && strings.HasSuffix(path, ".jsonl") {
			paths = append(paths, path)
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing transcripts: %w", err)
	}

	return paths, nil
}

// unreadFile is a transcript with lines that no run has read.
type unreadFile struct {
	path    string
	project string

	// depth is 0 for a main transcript and 1 for the transcript of a
	// subagent that is not a fork. The depth of a fork is greater than
	// the depth of its parent.
	depth int
}

// unread returns the transcripts under projects whose size differs from
// their read position.
//
// A fork starts with a copy of the lines of its parent, under the agent
// ID of the fork, and the database keeps the first copy of a line. So
// the order puts each parent before its forks. Claude Code writes the
// lines of the parent before it creates the fork. So a run that finds a
// fork also finds these lines, or an earlier run read them.
func unread(projects string, paths []string, offsets map[string]int64) ([]unreadFile, error) {
	var files []unreadFile

	for _, rel := range paths {
		path := filepath.Join(projects, rel)

		info, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("checking a transcript: %w", err)
		}

		if info.Size() == offsets[path] {
			continue
		}

		project, rest, _ := strings.Cut(rel, "/")
		file := unreadFile{path: path, project: project}

		if strings.Contains(rest, "/") {
			file.depth, err = subagentDepth(path)
			if err != nil {
				return nil, err
			}
		}

		files = append(files, file)
	}

	slices.SortStableFunc(files, func(a, b unreadFile) int {
		return cmp.Compare(a.depth, b.depth)
	})

	return files, nil
}

// subagentDepth returns the depth of the subagent transcript at path. It
// reads the .meta.json file that Claude Code writes next to the
// transcript. A subagent without a valid file counts as one that is not
// a fork.
func subagentDepth(path string) (int, error) {
	data, err := os.ReadFile(strings.TrimSuffix(path, ".jsonl") + ".meta.json")
	if errors.Is(err, fs.ErrNotExist) {
		return 1, nil
	}

	if err != nil {
		return 0, fmt.Errorf("reading the metadata of a subagent: %w", err)
	}

	var meta struct {
		IsFork bool `json:"isFork"`

		// SpawnDepth is one more than the depth of the parent. The main
		// conversation and each teammate have the depth 0.
		SpawnDepth int `json:"spawnDepth"`
	}

	err = json.Unmarshal(data, &meta)
	if err == nil && meta.IsFork {
		return 1 + meta.SpawnDepth, nil
	}

	return 1, nil
}

// file reads the lines of the transcript at path that follow its read
// position.
func (l *loader) file(ctx context.Context, path, project string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("opening a transcript: %w", err)
	}
	defer f.Close() //nolint:errcheck // The file is open only for reads.

	offset, err := startOffset(f, l.offsets[path])
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}

	_, err = f.Seek(offset, io.SeekStart)
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}

	l.reader.Reset(f)

	read := false

	for {
		data, err := l.reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			// A last line without a newline is one that Claude Code is
			// still writing. The next run reads it.
			break
		}

		if err != nil {
			return fmt.Errorf("reading %s: %w", path, err)
		}

		read = true
		offset += int64(len(data))
		l.batch.Offsets[path] = offset
		l.add(project, data)

		err = l.flushFull(ctx)
		if err != nil {
			return err
		}
	}

	if read {
		l.stats.files++
	}

	return nil
}

// startOffset returns the position in f at which the unread lines
// start, given the position that the last run reached. It returns 0
// when that position does not follow the end of a line, because Claude
// Code then rewrote the file.
func startOffset(f *os.File, offset int64) (int64, error) {
	if offset == 0 {
		return 0, nil
	}

	last := make([]byte, 1)

	_, err := f.ReadAt(last, offset-1)
	if errors.Is(err, io.EOF) {
		return 0, nil
	}

	if err != nil {
		return 0, fmt.Errorf("checking the read position: %w", err)
	}

	if last[0] != '\n' {
		return 0, nil
	}

	return offset, nil
}

// add decodes one line into the batch.
func (l *loader) add(project string, data []byte) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return
	}

	l.stats.lines++

	err := l.batch.Records.Add(project, data)
	if err != nil {
		l.stats.skipped++
	}
}

// flushFull commits the batch when it is full.
func (l *loader) flushFull(ctx context.Context) error {
	if l.batch.Records.Len() < batchSize && len(l.batch.Offsets) < batchSize {
		return nil
	}

	return l.flush(ctx)
}

// flush commits the batch and starts another one.
func (l *loader) flush(ctx context.Context) error {
	if len(l.batch.Offsets) == 0 {
		return nil
	}

	err := l.store.Write(ctx, &l.batch)
	if err != nil {
		return fmt.Errorf("writing a batch: %w", err)
	}

	l.batch = newBatch()

	return nil
}

func newBatch() store.Batch {
	return store.Batch{Offsets: map[string]int64{}, Records: transcript.Records{}}
}
