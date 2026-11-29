package cmdrules_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"go.jacobcolvin.com/dotfiles/tools/hook-router/cmdrules"
)

// fakeRemotes is a [cmdrules.RemoteResolver] for a fixed set of
// repositories. The commands of [TestCommandRulesCheck_LocalRemote]
// start in /work. The origin of /work is on another host, as the origin
// of a project checkout is.
func fakeRemotes(_ context.Context, dir, name string) (string, bool) {
	repos := map[string]map[string]string{
		"/work": {
			"origin": "git@github.com:o/r.git",
		},
		"/repos/cl": {
			"origin":   "/repos/up",
			"relative": "../up",
			"plain":    "up",
			"file":     "file:///repos/up",
			"https":    "https://github.com/o/r",
			"scp":      "git@github.com:o/r.git",
			"helper":   "ext::sh -c true",
		},
		"/repos/with space": {
			"origin": "/repos/up",
		},
	}

	url, ok := repos[dir][name]

	return url, ok
}

func TestCommandRulesCheck_LocalRemote(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		input string
		want  string
	}{
		// The directory of the repository.
		"-C names the repository": {
			input: "git -C /repos/cl fetch origin",
		},
		"relative -C from the start directory": {
			input: "cd /repos && git -C cl fetch -q origin main",
		},
		"two -C options": {
			input: "git -C /repos -C cl fetch origin",
		},
		"-C after another option": {
			input: "git -c protocol.file.allow=always -C /repos/cl fetch origin",
		},
		"cd before the call": {
			input: "cd /repos/cl && git pull --ff-only -- origin",
		},
		"relative cd": {
			input: "cd /repos; cd ./cl; git fetch origin",
		},
		"cd with an option": {
			input: "cd -P /repos/cl && git fetch origin",
		},
		"quoted directory": {
			input: `cd '/repos/with space' && git fetch origin`,
		},
		"directory in a variable": {
			input: `S=/repos; cd "$S/cl" && git fetch origin`,
		},
		"directory in an exported variable": {
			input: `export S=/repos && git -C ${S}/cl fetch origin`,
		},
		"directory below PWD": {
			input: `cd /repos && git -C "$PWD/cl" fetch origin`,
		},
		"directory below a home directory that the script sets": {
			input: "HOME=/repos; git -C ~/cl fetch origin",
		},
		"cd in the same subshell": {
			input: "(cd /repos/cl && git fetch origin)",
		},
		"cd in a subshell ends with the subshell": {
			input: "(cd /repos/cl && true); git fetch origin",
			want:  fetchDeniedReason,
		},
		"cd in a command substitution ends with it": {
			input: `x=$(cd /repos/cl && pwd); git fetch origin`,
			want:  fetchDeniedReason,
		},
		"directory in an unknown variable": {
			input: `git -C "$dir" fetch origin`,
			want:  fetchDeniedReason,
		},
		"directory in a variable from a command": {
			input: `S=/repos/cl; S=$(mktemp -d); cd "$S" && git fetch origin`,
			want:  fetchDeniedReason,
		},
		"directory in a loop variable": {
			input: `d=/repos/cl; for d in a b; do git -C "$d" fetch origin; done`,
			want:  fetchDeniedReason,
		},
		"assignment before a command name does not last": {
			input: `S=/repos/cl true; git -C "$S" fetch origin`,
			want:  fetchDeniedReason,
		},
		"cd back to an unknown directory": {
			input: "cd /repos/cl && cd - && git fetch origin",
			want:  fetchDeniedReason,
		},
		"popd": {
			input: "cd /repos/cl && popd && git fetch origin",
			want:  fetchDeniedReason,
		},
		"cd in a function body ends with it": {
			input: "f() { cd /repos/cl; }; git fetch origin",
			want:  fetchDeniedReason,
		},
		"cd in a process substitution ends with it": {
			input: "cat <(cd /repos/cl); git fetch origin",
			want:  fetchDeniedReason,
		},
		"appended variable": {
			input: `S=/tmp; S+=/repos/cl; git -C "$S" fetch origin`,
			want:  fetchDeniedReason,
		},
		"array element": {
			input: `S[1]=/repos/cl; git -C "$S" fetch origin`,
			want:  fetchDeniedReason,
		},
		"array": {
			input: `cd /repos/cl && S=(a) && git -C "$S" fetch origin`,
			want:  fetchDeniedReason,
		},
		"variable that a later export names": {
			input: `S=/repos/cl; export S; git -C "$S" fetch origin`,
		},
		"declare with an option": {
			input: `declare -x S=/repos/cl; git -C "$S" fetch origin`,
		},
		"parameter expansion with an operator": {
			input: `d=/repos/cl; git -C "${d:+/work}" fetch origin`,
			want:  fetchDeniedReason,
		},
		"bare cd goes home": {
			input: "HOME=/repos/cl; cd && git fetch origin",
		},
		"home directory that the text does not give": {
			input: "HOME=$(mktemp -d); git -C ~/repos/cl fetch origin",
			want:  fetchDeniedReason,
		},
		"command name that the text does not give": {
			input: `cd /repos/cl && "$EDITOR" notes && git fetch origin`,
		},
		"git-dir option": {
			input: "git -C /repos/cl --git-dir=/work/.git fetch origin",
			want:  fetchDeniedReason,
		},

		// The URL of the remote.
		"relative URL": {
			input: "git -C /repos/cl fetch relative",
		},
		"plain URL": {
			input: "git -C /repos/cl fetch plain",
		},
		"file URL": {
			input: "git -C /repos/cl fetch file",
		},
		"https URL": {
			input: "git -C /repos/cl fetch https",
			want:  fetchDeniedReason,
		},
		"scp URL": {
			input: "git -C /repos/cl pull scp main",
			want:  pullDeniedReason,
		},
		"remote helper URL": {
			input: "git -C /repos/cl fetch helper",
			want:  fetchDeniedReason,
		},
		"remote of the start directory on another host": {
			input: "git fetch origin",
			want:  fetchDeniedReason,
		},

		// The word that names the remote.
		"option value before the remote": {
			input: "git -C /repos/cl fetch --depth 1 origin",
		},
		"remote in a variable": {
			input: "r=origin; git -C /repos/cl fetch $r",
		},
		"refspec with a colon after the remote": {
			input: "git -C /repos/cl fetch origin main:refs/remotes/origin/main",
		},
		"first remote decides": {
			input: "git -C /repos/cl fetch https origin",
			want:  fetchDeniedReason,
		},
		"remote URL before a word that names a remote": {
			input: "git -C /repos/cl fetch git@github.com:o/r origin",
			want:  fetchDeniedReason,
		},
		"remote in an unknown variable": {
			input: `git -C /repos/cl fetch "$r" origin`,
			want:  fetchDeniedReason,
		},
		"unknown remote": {
			input: "git -C /repos/cl fetch upstream",
			want:  fetchDeniedReason,
		},
		"no remote": {
			input: "git -C /repos/cl fetch -q",
			want:  fetchDeniedReason,
		},
		"all remotes": {
			input: "git -C /repos/cl fetch --all origin",
			want:  fetchDeniedReason,
		},
		"several remotes": {
			input: "git -C /repos/cl fetch --multiple origin https",
			want:  fetchDeniedReason,
		},
		"all remotes after the remote": {
			input: "git -C /repos/cl fetch origin --all",
			want:  fetchDeniedReason,
		},
		"several remotes after the remote": {
			input: "git -C /repos/cl fetch origin --multiple https",
			want:  fetchDeniedReason,
		},
		"short option for several remotes": {
			input: "git -C /repos/cl fetch -m origin https",
			want:  fetchDeniedReason,
		},
		"short option for several remotes among others": {
			input: "git -C /repos/cl fetch -qm origin https",
			want:  fetchDeniedReason,
		},
		"start of the name of --multiple": {
			input: "git -C /repos/cl fetch --mul origin https",
			want:  fetchDeniedReason,
		},
		"start of the name of --all": {
			input: "git -C /repos/cl fetch origin --al",
			want:  fetchDeniedReason,
		},
		"strategy option that holds an m": {
			input: "git -C /repos/cl pull -Xhistogram origin",
		},
		"key that holds an m": {
			input: "git -C /repos/cl pull -Sme@example.com origin",
		},
		"long option with an unknown value": {
			input: `git -C /repos/cl fetch --depth="$n" origin`,
		},
		"short option with an unknown value": {
			input: `git -C /repos/cl pull -X"$s" origin`,
		},
		"option with a value from a command": {
			input: `git -C /repos/cl fetch -j"$(nproc)" origin`,
		},
		"option in a variable": {
			input: `o=--shallow-since=12:00; git -C /repos/cl fetch "$o" origin`,
		},
		"push to a local remote": {
			input: "git -C /repos/cl push origin main",
			want:  pushDeniedReason,
		},

		// A repository that the script creates.
		"clone of a local repository": {
			input: `git init -q up && git -C up commit -q --allow-empty -m i && git clone -q up cl && git -C cl fetch origin`,
		},
		"clone then cd": {
			input: `cd /tmp/new && git clone -q --no-checkout file://$PWD/up c && cd c && git pull --ff-only -- origin`,
		},
		"clone in an unknown directory": {
			input: `d=$(mktemp -d); cd "$d" && git clone -q "$d/up" cl && git -C cl fetch origin`,
		},
		"clone in a subshell": {
			input: "(git clone -q ../up cl) && git -C cl fetch origin",
		},
		"clone that names its remote": {
			input: "git clone -q -o src ../up cl && git -C cl fetch src",
		},
		"clone that names its remote with an equals sign": {
			input: "git clone -q --origin=src ../up cl && git -C cl fetch src",
		},
		"clone under another remote name": {
			input: "git clone -q -o src ../up cl && git -C cl fetch origin",
			want:  fetchDeniedReason,
		},
		// The clone rule leaves a URL in an unknown variable alone,
		// but a resolved one counts as the URL that it is.
		"clone of a remote URL in a variable": {
			input: `u=https://github.com/o/r; git clone "$u" cl && git -C cl fetch origin`,
			want:  fetchDeniedReason,
		},
		"clone of an unknown URL": {
			input: `git clone "$REPO_URL" cl && git -C cl fetch origin`,
			want:  fetchDeniedReason,
		},
		"clone of a URL from a command": {
			input: `git clone $(cat url.txt) cl && cd cl && git pull origin main`,
			want:  pullDeniedReason,
		},
		"clone of an unknown URL with a path below it": {
			input: `git clone "$host:o/r" cl && git -C cl fetch origin`,
			want:  fetchDeniedReason,
		},
		"clone of an unknown URL with a port below it": {
			input: `git clone "$scheme//host:22/r" cl && git -C cl fetch origin`,
			want:  fetchDeniedReason,
		},
		"clone of a plain word before an expansion": {
			input: `git clone "repo$suffix" cl && git -C cl fetch origin`,
			want:  fetchDeniedReason,
		},
		"clone of an unknown URL after option values": {
			input: `git clone -qb main --depth 1 -c a.b=c --filter=blob:none --reference ref "$url" cl && git -C cl fetch origin`,
			want:  fetchDeniedReason,
		},
		"clone of an unknown URL after a short option name": {
			input: `git clone --dep 1 -- "$url" cl && git -C cl fetch origin`,
			want:  fetchDeniedReason,
		},
		"clone of a local path after option values": {
			input: `git clone -qb main --depth=1 -j 2 -b"$b" ../up "$dir" && git -C cl fetch origin`,
		},
		"clone of a path below an unknown variable": {
			input: `git clone -q "$d"/up cl && git -C cl fetch origin`,
		},
		"clone that names its remote in a word of short options": {
			input: "git clone -qo src ../up cl && git -C cl fetch src",
		},
		"clone that names its remote with an attached value": {
			input: "git clone -osrc ../up cl && git -C cl fetch src",
		},
		"clone that names its remote after the repository": {
			input: "git clone ../up cl -o src && git -C cl fetch src",
		},
		"clone that names its remote with an attached variable": {
			input: `n=src; git clone -o"$n" ../up cl && git -C cl fetch src`,
		},
		"clone that names its remote with an attached unquoted variable": {
			input: "n=src; git clone -qo$n ../up cl && git -C cl fetch src",
		},
		"clone under an unknown remote name": {
			input: `git clone -o "$name" ../up cl && git -C cl fetch origin`,
			want:  fetchDeniedReason,
		},
		"clone after the fetch": {
			input: "git -C cl fetch origin && git clone -q ../up cl",
			want:  fetchDeniedReason,
		},
		"remote of an existing repository before an earlier clone": {
			input: "git clone -q ../up cl && cd /work && git fetch origin",
			want:  fetchDeniedReason,
		},
		"remote add of a local path": {
			input: "git init -q cl && git -C cl remote add src ../up && git -C cl fetch src",
		},
		"remote add of a path in a variable": {
			input: `S=/tmp/s; git -C cl remote add -f src "$S/up" && git -C cl fetch src`,
		},
		"remote add of a path below an unknown variable": {
			input: `git -C cl remote add src "./$name" && git -C cl fetch src`,
		},
		"remote add with an option after the URL": {
			input: "git -C cl remote add src ../up --tags && git -C cl fetch src",
		},
		"remote add with option values": {
			input: "git -C cl remote add -t main -ft dev --master main src ../up && git -C cl fetch src",
		},
		"remote add with attached option values": {
			input: "git -C cl remote add --track=dev -tmain src ../up -m main && git -C cl fetch src",
		},
		"remote add of a URL": {
			input: "git -C cl remote add src https://github.com/o/r && git -C cl fetch src",
			want:  fetchDeniedReason,
		},
		"remote add of an unknown URL": {
			input: `git -C cl remote add src "$url" && git -C cl fetch src`,
			want:  fetchDeniedReason,
		},
		"remote add without a URL": {
			input: "git remote add src && git -C cl fetch src",
			want:  fetchDeniedReason,
		},
		"remote add under an unknown name": {
			input: `git remote add "$name" ../up && git -C cl fetch src`,
			want:  fetchDeniedReason,
		},

		// A URL that the script changes.
		"set-url to another host": {
			input: "cd /repos/cl && git remote set-url origin https://github.com/o/r && git fetch origin",
			want:  fetchDeniedReason,
		},
		"set-url to an unknown URL": {
			input: `cd /repos/cl && git remote set-url --push origin "$url" && git fetch origin`,
			want:  fetchDeniedReason,
		},
		"set-url of a fresh clone": {
			input: "git clone -q ../up cl && git -C cl remote set-url origin https://github.com/o/r && git -C cl fetch origin",
			want:  fetchDeniedReason,
		},
		"set-url to a local path": {
			input: "cd /repos/cl && git remote set-url origin ../other && git fetch origin",
		},
		"set-url of another remote": {
			input: "cd /repos/cl && git remote set-url gh https://github.com/o/r && git fetch origin",
		},
		"remove and add of a remote": {
			input: "cd /repos/cl && git remote remove origin && git remote add origin https://github.com/o/r && git fetch origin",
			want:  fetchDeniedReason,
		},
		"add of a remote with a long option after the URL": {
			input: "cd /repos/cl && git remote remove origin && git remote add origin https://github.com/o/r --no-tags && git fetch origin",
			want:  fetchDeniedReason,
		},
		"add of a remote with a short option after the URL": {
			input: "cd /repos/cl && git remote remove origin && git remote add origin https://github.com/o/r -f && git fetch origin",
			want:  fetchDeniedReason,
		},
		"set-url without a URL": {
			input: "cd /repos/cl && git remote set-url origin && git fetch origin",
		},
		"local URL after a URL on another host": {
			input: "git -C a remote add src https://github.com/o/r && git -C b remote add src ../up && git -C a fetch src",
			want:  fetchDeniedReason,
		},
		"config of a URL": {
			input: "cd /repos/cl && git config remote.origin.url https://github.com/o/r && git fetch origin",
			want:  fetchDeniedReason,
		},
		"config set of a URL": {
			input: "cd /repos/cl && git config set --local remote.origin.URL git@github.com:o/r && git fetch origin",
			want:  fetchDeniedReason,
		},
		"config of an unknown URL": {
			input: `cd /repos/cl && git config remote.origin.url "$url" && git fetch origin`,
			want:  fetchDeniedReason,
		},
		"config of a key that the text does not give": {
			input: `cd /repos/cl && git config "$key" value && git fetch origin`,
		},
		"config that reads a URL": {
			input: "cd /repos/cl && git config --get remote.origin.url && git fetch origin",
		},
	}

	rules := cmdrules.New(canonicalRules().Rules(), cmdrules.WithRemoteResolver(fakeRemotes))

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, got, matched := rules.Check(t.Context(), mustParse(t, tt.input), "/work")
			assert.Equal(t, tt.want != "", matched)
			assert.Equal(t, tt.want, got)
		})
	}
}

// Without a known start directory, a relative path does not name a
// repository. Without a [cmdrules.RemoteResolver], only the remotes
// that the script sets have a URL.
func TestCommandRulesCheck_LocalRemoteUnknown(t *testing.T) {
	t.Parallel()

	withResolver := cmdrules.New(canonicalRules().Rules(), cmdrules.WithRemoteResolver(fakeRemotes))

	tests := map[string]struct {
		rules *cmdrules.Engine
		input string
		dir   string
		want  string
	}{
		"relative directory without a start directory": {
			rules: withResolver,
			input: "git -C cl fetch origin",
			want:  fetchDeniedReason,
		},
		"start directory names the repository": {
			rules: withResolver,
			input: "git fetch origin",
			dir:   "/repos/cl",
		},
		"existing repository without a resolver": {
			rules: canonicalRules(),
			input: "git fetch origin",
			dir:   "/repos/cl",
			want:  fetchDeniedReason,
		},
		"clone without a resolver": {
			rules: canonicalRules(),
			input: "git clone -q ../up cl && git -C cl fetch origin",
			dir:   "/work",
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, got, matched := tt.rules.Check(t.Context(), mustParse(t, tt.input), tt.dir)
			assert.Equal(t, tt.want != "", matched)
			assert.Equal(t, tt.want, got)
		})
	}
}
