package closer

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// printArg makes [TestUncommittedLeavesOutMountPoints] print the
// uncommitted changes of its working directory. It is an argument and not a
// variable, because go test repeats a package when a variable that its
// tests read has another value.
const printArg = "print-uncommitted"

// sandboxMounts mounts over paths of a repository as the Linux sandbox of
// Claude Code does. The arguments form a command that prints the
// uncommitted changes. The script runs it before and after git clean, which
// fails on each mount point.
const sandboxMounts = `
for stub in .bashrc .claude/hooks tools/hooks; do mount --bind /dev/null "$stub"; done
mount --bind .mcp.json .mcp.json
mount -o remount,bind,ro .mcp.json
"$@"
git clean -qfd 2>/dev/null && echo clean: 0 || echo "clean: $?"
git checkout -q a.txt
"$@"
`

func TestGitReadsNoFileOfDeveloper(t *testing.T) {
	t.Parallel()

	const canary = "canary.txt"

	f := newGitFixture(t)
	xdg := filepath.Join(f.tmp, "xdg")
	ignore := f.write("*\n", f.tmp, "ignore")
	attributes := f.write("* developer\n", f.tmp, "attributes")
	named := fmt.Sprintf("[core]\n\texcludesFile = %q\n\tattributesFile = %q\n", ignore, attributes)

	// git looks for each of these files for every repository.
	for _, dir := range []string{filepath.Join(xdg, "git"), filepath.Join(f.home, ".config", "git")} {
		f.write("*\n", dir, "ignore")
		f.write("* developer\n", dir, "attributes")
		f.write(named, dir, "config")
	}

	f.write(named, f.home, ".gitconfig")

	tests := map[string]struct {
		args   []string
		want   string
		status int
	}{
		// git check-ignore exits with 1 when no pattern ignores the path.
		"ignore files": {args: []string{"check-ignore", "--verbose", canary}, status: 1},
		"attributes files": {
			args: []string{"check-attr", "developer", "--", canary}, want: canary + ": developer: unspecified\n",
		},

		// git var prints the path of a system file unless git skips the
		// file, and then it exits with 1.
		"system config":     {args: []string{"var", "GIT_CONFIG_SYSTEM"}, status: 1},
		"system attributes": {args: []string{"var", "GIT_ATTR_SYSTEM"}, status: 1},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cmd := exec.CommandContext(t.Context(), gitPath, tc.args...)
			cmd.Dir = f.repo
			cmd.Env = append([]string{"HOME=" + f.home, "XDG_CONFIG_HOME=" + xdg, "PATH=" + systemPath}, gitEnv()...)

			out, err := cmd.Output()
			if tc.status == 0 {
				require.NoError(t, err)
			}

			assert.Equal(t, tc.want, string(out))
			assert.Equal(t, tc.status, cmd.ProcessState.ExitCode())
		})
	}
}

func TestFailedCommandCanRunAgain(t *testing.T) {
	t.Parallel()

	const project = "a b'$(c)"

	f := newFixture(t)
	f.init()
	f.fail("list")

	text, _, found := strings.Cut(f.refused("untriaged", "--project", project), " failed in "+f.repo+":\n")
	require.True(t, found, text)
	f.pass("list")

	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", strings.TrimPrefix(text, "aven-ultra: "))
	cmd.Env = f.command().Env

	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Equal(t, [][]string{{"list", "--json", "--open", "--project", project}}, f.ran("list"))
}

func TestUncommittedLeavesOutMountPoints(t *testing.T) {
	t.Parallel()

	if flag.Arg(0) == printArg {
		text, err := uncommitted(".")
		require.NoError(t, err)
		fmt.Printf("uncommitted: %q\n", text)

		return
	}

	const (
		changed = " M a.txt\n"
		plain   = "?? build/\n?? data/\n?? empty.txt\n?? notes.txt\n?? tools/\n" + `?? "t\303\253st/"`
	)

	tests := map[string]struct {
		want    []string
		mounted bool
	}{
		"without a mount": {want: []string{changed + "?? .bashrc\n?? .claude/\n?? .mcp.json\n" + plain}},
		"with the mounts": {mounted: true, want: []string{changed + plain, ""}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newGitFixture(t)
			f.commitFile(f.repo, "a.txt", "a\n", "a")
			f.write("settings.local.json\n", f.repo, ".git", "info", "exclude")

			// The mounts cover the empty files except empty.txt.
			for name, text := range map[string]string{
				"a.txt": "b\n", ".bashrc": "", ".claude/hooks": "", ".claude/settings.local.json": "{}",
				".mcp.json": "", "empty.txt": "", "notes.txt": "note", "build/a": "a", "build/b": "b",
				"tools/hooks": "", "tools/real.txt": "real", "t\u00ebst/x": "x", "data/\u00f1": "n",
			} {
				f.write(text, f.repo, name)
			}

			run := func(args ...string) (string, error) {
				env := append(gitEnv(), "PATH="+systemPath)
				cmd := exec.CommandContext(t.Context(), "/bin/sh", args...)
				cmd.Dir, cmd.Env = f.repo, env

				out, err := cmd.CombinedOutput()

				return string(out), err
			}

			script := `"$@"`

			if tc.mounted {
				_, err := run("-c", "unshare -rm true")
				if err != nil {
					t.Skip("the test needs a mount namespace of an unprivileged user")
				}

				script = `exec unshare -rm sh -ec '` + sandboxMounts + `' sh "$@"`
			}

			out, err := run(
				"-ec",
				script,
				"sh",
				testBinary,
				"-test.run=^TestUncommittedLeavesOutMountPoints$",
				printArg,
			)
			require.NoError(t, err, out)

			want := []string{}
			for _, text := range tc.want {
				want = append(want, fmt.Sprintf("%q", text))
			}

			assert.Equal(t, want, prefixed(out, "uncommitted: "))

			if tc.mounted {
				assert.Equal(t, []string{"1"}, prefixed(out, "clean: "))
			}
		})
	}
}

func TestMountPointsDecodeEscapes(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	stub := f.write("", f.tmp, "a b")
	escaped := strings.ReplaceAll(stub, " ", `\040`)
	file := f.write("1 0 254:2 / / rw - ext4 /dev/vda2 rw\n"+
		"2907 2825 254:2 "+escaped+" "+escaped+" ro - ext4 /dev/vda2 rw\n", f.tmp, "mountinfo")

	mounts := mountPoints(file)
	assert.Equal(t, map[string]bool{"/": true, stub: true}, mounts)
	assert.True(t, sandboxStub(stub, mounts))
	assert.Empty(t, mountPoints(filepath.Join(f.tmp, "missing")))
}

func TestSandboxStub(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	empty, full := f.write("", f.tmp, "empty"), f.write("x", f.tmp, "full")
	link := filepath.Join(f.tmp, "link")
	require.NoError(t, os.Symlink(os.DevNull, link))

	tests := map[string]struct {
		path  string
		mount string
		want  bool
	}{
		"an empty file that is a mount point": {path: empty, mount: empty, want: true},
		"another empty file":                  {path: empty, mount: full},
		"a mount point with content":          {path: full, mount: full},
		"a link to the null device":           {path: link, mount: link},
		"a missing path":                      {path: filepath.Join(f.tmp, "missing"), mount: full},

		// The device number of the null device is that of Linux.
		"the null device": {path: os.DevNull, want: runtime.GOOS == "linux"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, sandboxStub(tc.path, map[string]bool{tc.mount: true}))
		})
	}
}
