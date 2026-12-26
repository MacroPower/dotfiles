// Mcp-git is an MCP server (stdio transport) that exposes git
// operations that contact a remote, and tools that add and remove
// linked worktrees.
//
// git_clone keeps one shared clone of a repository at the destination
// that the dest input names, and it gives each caller a checkout of
// its own in that clone. It clones the repository if the destination
// does not already exist, and it fetches on each call, holding a flock
// on <dest>.lock beside the destination. It makes the dest input
// absolute first, as [filepath.Abs] does. Every spelling of one path,
// such as a relative path or a path with a trailing slash, therefore
// names the same destination and the same lock file. The Checkouts
// section describes the checkouts.
//
// git_clone names the remote of a new clone origin, and it fetches
// into an existing destination from origin. clone.defaultRemoteName of
// the git config does not change that name.
//
// When the destination holds a corrupt .git directory, git_clone
// renames the destination to <dest>.corrupt-<timestamp> and clones
// again. The checkouts of the old clone move with it. A .git
// directory is corrupt when git reports that it is not a git
// repository, such as a directory without HEAD. It is also corrupt
// when it has no config file, or when git cannot parse a line or a
// value of a config file of the directory. The config files of the
// directory are config, and config.worktree when
// extensions.worktreeConfig is set. A crash can cut such a file
// short, such as inside the boolean of core.filemode.
//
// A cut inside the name of an extension in the config file leaves the
// name of an extension that git does not know. git_clone therefore
// counts a .git directory whose config file names such an extension as
// corrupt. A repository that a later git made with a new extension
// moves aside too.
//
// The result of git_clone names the path that the old clone moved to.
// When the call fails after the move, the error ends with that path,
// because the destination then does not hold the old clone.
//
// git can also fail for another reason when git_clone checks the .git
// directory. For example, the server cannot start git, a signal kills
// git, or git cannot parse another config file than those of the .git
// directory. Examples of such files are the global or system config
// and a file that an include directive names. The clone can then be
// healthy, so git_clone leaves the destination in place. The error
// says that git_clone could not open the repository. It names the
// .git directory, and it ends with the cause.
//
// git_clone refuses a destination whose repository has no origin
// remote, and a destination whose origin remote has a URL other than
// the url input. It compares the two URLs after git applies the
// url.<base>.insteadOf rewrites of the git config to each URL. A new
// clone authenticates with the token of GH_TOKEN when git connects to
// github.com over https after those rewrites.
//
// git_clone also refuses a destination whose origin remote has no URL,
// and the error says that the remote has none. The git config defines
// such a remote when it sets another key of the remote, such as
// remote.origin.pushurl, and stores no URL in remote.origin.url.
//
// git_clone also refuses a destination whose origin remote has a URL
// that git_clone refuses as the url input, and the error says so. An
// http URL is such a URL when the server runs without
// --allow-insecure, and so are a local path and a file:// URL.
// git_clone checks the URL after the rewrites. It does not fetch from
// such a URL, whatever the url input holds, so the error does not
// name the URL. The error tells the caller to choose another dest, or
// to delete the directory and retry.
//
// When the origin remote has another URL, the error names both URLs
// before the rewrites. For the origin remote, it names the URL that
// the git config of the destination stores, when git_clone accepts
// that URL as the url input. A call that passes that URL as the url
// input matches the destination. The git config does not always store
// such a URL. For example, a file under .git/remotes can define the
// origin remote. The git config can also store for it a URL that
// git_clone refuses as the url input, such as an alias gh:org/repo
// that a rewrite expands. The error then names another url input that
// matches the destination, such as the URL that the rewrite gives for
// the alias.
//
// git_clone also refuses a destination whose origin remote matches no
// url input that git_clone accepts, and the error says so. For
// example, the git config can hold a second rewrite that changes the
// URL that the first rewrite gives for the alias. git applies the
// first rewrite when it reads the origin remote. It applies the second
// rewrite when a call passes that URL as the url input. The error
// names no URL, and it tells the caller to choose another dest, or to
// delete the directory and retry.
//
// The git config can store a credential in a URL, such as in the base
// of a rewrite. The tool result must not hold that credential, so the
// error names each URL without its password. It also names each URL
// without its user. An ssh URL and an SCP-style URL such as
// git@host:path keep the user, which is a login name.
//
// git_fetch, git_pull, and git_push operate on an existing local
// repository. They resolve its git directory (worktree-aware), and
// they take a flock on <gitdir>/mcp-git.lock. They check each URL of
// the named remote that the call uses, and they run the corresponding
// git subcommand with captured output. Each call authenticates with
// the token of GH_TOKEN when git connects to github.com over https.
// Remote and ref inputs are plain names, never URLs or refspecs, so a
// caller cannot express a remote delete or a force push (git_push
// offers force_with_lease explicitly).
//
// git_fetch, git_pull, and git_push report that a path is not a git
// repository only when git finds no repository from the path. git can
// also find a repository and fail to open it, such as a repository
// whose git config holds a line that git cannot parse. The error then
// says that the tool could not open the repository. It names the path,
// and it ends with the message of git, which gives the cause. The
// tools report a path that names no directory in the same way.
//
// git_fetch, git_pull, and git_push do not trust the git config of
// the repository. The server runs with the privileges of the user,
// outside any sandbox that confines the caller. The caller can write
// the git config of each repository under a path that its sandbox
// lets it write. The tools therefore keep git from running the
// commands that this config names. They also keep the config from
// choosing the working tree, the refs that a push updates, and the
// server that receives a credential. No tool input changes what the
// Hooks, Config Commands, Remotes, Connections, Working Tree, Pushed
// Refs, and Submodules sections describe. The Limits section names
// what the tools do not cover.
//
// git_worktree_add and git_worktree_remove add and remove a linked
// worktree of an existing local repository. A checkout can download
// objects through git-lfs or from the promisor remote of a partial
// clone, so they guard against the git config of the repository as
// git_pull does. The Worktrees section describes the paths that they
// accept.
//
// # Hooks
//
// The tools never run a hook, because the caller can edit the code
// that a hook runs. They point core.hooksPath at /dev/null, so git
// runs no hook file. Git 2.54 and later also run each hook that the
// git config defines with hook.<name>.command. The tools list those
// hooks in every config file, and they disable each hook by its name.
//
// git_clone runs no hook either. It points core.hooksPath at
// /dev/null, so git runs no hook file of the template directory. The
// git config of a new clone does not exist before the clone. git_clone
// therefore lists the hooks that the system config, the global
// config, and the config of the command line define. It disables each
// hook by its name. A git clone does not read the config of a
// repository that holds the working directory of the server, so the
// list leaves that config out. Each later command of git_clone
// disables the hooks that the config of its repository or checkout
// lists.
//
// A pre-push hook is repository policy, so git_push reports the
// pre-push hooks that it skips. The result of a successful push names
// the executable pre-push hook file and each enabled pre-push hook
// that git config defines. The result also tells the caller to run
// the checks of each hook itself, inside its sandbox.
//
// A post-checkout hook often prepares a new worktree, so
// git_worktree_add and git_worktree_remove report the hooks that they
// skip in the same way. The result of git_worktree_add names each
// post-checkout, post-index-change, and reference-transaction hook,
// and it tells the caller to run the steps of each hook in the new
// worktree. git reads the status of a worktree before it removes the
// worktree, and the status can write the index. The result of
// git_worktree_remove therefore names each post-index-change hook. A
// removal with force does not read the status, and its result does not
// name a hook. git does not read the status of a worktree whose
// directory is missing either, so the result of its removal does not
// name a hook.
//
// git_push fails before it contacts the remote when git cannot name
// the hook file, or when git hook list ends without an exit status.
// For example, a signal kills git, or the server cannot start git.
// The error ends with the cause. When git hook list exits with an
// error status, the result names no hook of the git config. That
// command exits 1 when it finds no hook, and git 2.53 and earlier
// lack the subcommand.
//
// # Config Commands
//
// Git options and environment variables turn off each command that
// the git config names under a fixed key:
//
//   - core.fsmonitor and core.alternateRefsCommand get a value on the
//     command line. A fetch therefore lists no ref of an alternate
//     object store, and it can download an object that the alternate
//     holds.
//   - core.sshCommand, core.askPass, core.gitProxy, core.editor, and
//     sequence.editor lose to the variables GIT_SSH_COMMAND,
//     GIT_ASKPASS, GIT_PROXY_COMMAND, GIT_EDITOR, and
//     GIT_SEQUENCE_EDITOR. The server sets both editor variables to
//     true, and it sets each other variable that its own environment
//     does not set.
//   - maintenance.auto is false, so no command starts git
//     maintenance. Maintenance runs the pre-auto-gc hook and the
//     commands of gc.recentObjectsHook.
//   - --upload-pack and --receive-pack name the programs that serve a
//     fetch and a push. They win over remote.<name>.uploadpack and
//     remote.<name>.receivepack for the remote of the call.
//   - git_push passes --no-signed, so push.gpgSign does not start the
//     program of gpg.program.
//   - git_clone passes --no-lazy-fetch when it reads the history of a
//     shallow clone, before it checks the config. In a partial clone,
//     git therefore does not fetch a missing commit from the promisor
//     remote with the commands and the URL of the config.
//
// Git has no option that turns off the commands of the other keys.
// The config chooses a part of the name of such a key, or the key
// holds a list. The tools read the git config, and they refuse a
// repository whose own config files set one of these keys:
//
//   - git_fetch, git_pull, and git_push refuse credential.helper,
//     credential.<url>.helper, remote.<name>.uploadpack, and
//     remote.<name>.receivepack.
//   - git_pull also refuses the clean, smudge, and process keys of
//     filter.<name>, merge.<name>.driver, gpg.program,
//     gpg.<format>.program, and gpg.ssh.defaultKeyCommand. A pull
//     updates the working tree and can write commits, so it reads
//     these keys.
//   - git_pull also refuses keys of git-lfs. The clean and smudge keys
//     of lfs.extension.<name> name a command, and so do the path and
//     args keys of lfs.customtransfer.<name>. lfs.storage names the
//     directory where git-lfs writes each object that it downloads,
//     and that directory can lie outside every --allow-dir. When the
//     global config defines git-lfs as a filter, git-lfs reads these
//     keys from the config of the repository during a pull.
//   - git_worktree_add and git_worktree_remove refuse each key that
//     git_pull refuses. The checkout of a new worktree runs the
//     filters of the git config. git-lfs and a partial clone download
//     each object that the checkout lacks, and each download reads the
//     credential helpers and the http keys of the config. A removal
//     reads the status of the worktree, and the status runs the clean
//     command of a filter. git_worktree_remove reads the config in the
//     worktree that it removes, which adds the worktree config of that
//     worktree.
//   - git_clone refuses in its fetch each key that git_fetch refuses.
//     It refuses each key that git_worktree_add refuses before it adds
//     a checkout. It also refuses those keys in the config of a
//     checkout, before it runs a git command there.
//   - git_worktree_add and git_worktree_remove also refuse each
//     includeIf.<condition>.path key. git reads the file of such a key
//     only where its condition holds, such as in the git directory or
//     on the branch of a new worktree. The server reads the config
//     before that worktree exists, so it cannot see the keys of the
//     file.
//
// The error names each key. The caller cannot write the system
// config, the global config, or the environment of the server, so
// these three can set the same keys. For a repository that git_pull
// alone refuses, the caller runs git_fetch, and then it merges or
// rebases inside its sandbox. The sandbox keeps git in Bash from
// writing the worktrees of a repository. The error of a worktree tool,
// and of a git_clone checkout, therefore tells the caller only to
// remove each key or to move it to the global config.
//
// # Remotes
//
// The tools reach a remote over https and ssh. With --allow-insecure,
// they also reach it over http and the git protocol. git_fetch,
// git_pull, and git_push check each URL of the remote that the call
// uses, as git_clone checks its url input and the remote of its
// fetch. The git config can rewrite a URL, and it can name the
// transport of a remote. The tools therefore set GIT_ALLOW_PROTOCOL,
// and git refuses every other transport for each URL that it
// resolves. The ext transport, which runs a command from the URL, is
// one of the transports that git refuses.
//
// The tools also refuse a remote on the local file system, such as a
// path or a file:// URL. Git reaches such a repository by starting
// upload-pack or receive-pack in it. That process runs the hooks and
// the config commands of the other repository, because it does not
// inherit the options of the server.
//
// git_fetch, git_pull, and git_push also refuse a remote that has no
// URL. The git config defines such a remote when it sets another key
// of the remote, such as remote.<name>.fetch, and stores no URL in
// remote.<name>.url. The error says that the remote has no URL, and it
// names that key. git pushes to the push URLs of a remote, so git_push
// refuses the remote only when remote.<name>.pushurl stores no URL
// either. Its error names both keys.
//
// git_fetch, git_pull, and git_push report an unknown remote only when
// git finds no remote of that name in the repository. git can also
// fail to read a remote that the git config defines, such as a remote
// whose remote.<name>.url key has no value. The error then says that
// the tool could not read the remote, and it names the remote and the
// repository.
//
// # Connections
//
// Git sends a credential over the https connection to the host of the
// remote. The credential is the token of GH_TOKEN for github.com, or
// the answer of a credential helper of the global config. The config
// of a repository can point that connection at another server. An
// http key can name a proxy, an address for the host, or the
// certificates that git trusts.
//
// Git has no option that overrides an http key for every URL, because
// a key of the form http.<url>.<name> wins over http.<name>.
// git_fetch, git_pull, and git_push therefore refuse a repository
// whose own config files set a key under http, whatever its value is.
// They also refuse remote.<name>.proxy and
// remote.<name>.proxyAuthMethod, which win over http.proxy. The error
// names each key. The system config, the global config, and the
// environment of the server can set the same keys.
//
// # Working Tree
//
// git_fetch, git_pull, and git_push check these paths against
// --allow-dir: the path of the call, the common git directory, and
// the working tree. The git config of the repository can name the
// working tree with core.worktree. The tools therefore ask git for
// the working tree, and they refuse a working tree outside every
// --allow-dir. They pass the path that they checked to git with
// --work-tree, which wins over core.worktree. git_pull refuses a
// repository that has no working tree, such as a bare repository.
//
// The tools take a repository for one without a working tree only
// when git says that it has none. git can also fail to name the
// working tree. For example, a signal kills git, or the server cannot
// start git. The tool then fails before it contacts the remote. The
// error names the repository, and it ends with the cause.
//
// An --allow-dir can hold paths that the sandbox of the caller cannot
// write, such as another checkout or the hooks directory of its git
// directory. Git runs a file in a hooks directory as a hook. The
// working tree must therefore hold the git directory of the
// repository. Git must find that git directory from the working tree,
// through a .git directory or a .git file.
//
// A sandbox can let the caller write a git directory but not its
// hooks, such as the git directory of the main checkout for a session
// in a linked worktree. The caller can then write a .git file there
// that points git at its own git directory. It can also move aside
// HEAD and the other entries that mark a git directory. The git
// directory of each checkout has the name .git, so the tools refuse a
// working tree when a component of its path is .git. The comparison
// ignores case, because the file system of macOS ignores case. The
// tools also refuse a working tree that is a git directory with
// another name, such as a bare repository, or that lies inside one.
//
// git_clone runs each command in a checkout with --work-tree set to
// that checkout. The caller can write the config.worktree file of its
// checkout, and core.worktree in that file names another directory.
// git then writes the files of the remote into the checkout all the
// same.
//
// # Pushed Refs
//
// git_push updates the branch or the tag that the call names, or the
// current branch when the call names no ref. It updates the ref of
// the remote that has the same full name. A call that names no ref
// and sets tags pushes the tags alone, as git push --tags does.
//
// The git config of the repository cannot name another ref. git_push
// passes a refspec that names the full ref on both sides. Git maps a
// plain name through remote.<name>.push, push.default, and the
// upstream of the branch, and it takes a refspec with two sides as it
// is. git_push also sets remote.<name>.mirror to false, and it passes
// --no-follow-tags, which wins over push.followTags.
//
// git_push sends no push option. Git sends each push option to the
// remote, and the server acts on it. A GitLab server can create a
// merge request for merge_request.create, and it can merge that
// request into another branch. git_push sets push.pushOption to an
// empty value, which clears the push options that the config files
// set.
//
// Git applies push.autoSetupRemote only to a push without a refspec,
// so git_push applies the key itself. When the key is true, a call
// that names no ref records the upstream of a branch that has none.
// The upstream is a setting of the local repository.
//
// A call that names no ref fails when HEAD names no branch. A call
// fails when its ref names both a branch and a tag. The caller then
// names refs/heads/<name> or refs/tags/<name>.
//
// # Submodules
//
// git_fetch and git_pull never fetch a submodule, and git_pull never
// updates the working tree of a submodule. Git does both with a git
// command of its own, and that command reads the git config of the
// submodule. The caller fetches a submodule with a git_fetch call of
// its own.
//
// git_clone never fetches or updates a submodule either. When it moves
// a checkout, it reads the status without the changes inside each
// submodule, and it runs git checkout quietly. Otherwise git runs git
// in each populated submodule, with the git config of the submodule,
// which git_clone does not read.
//
// git_push never pushes a submodule, and it never checks one. It sets
// push.recurseSubmodules to no, which also wins over
// submodule.recurse. With on-demand or only, git starts a push in
// each submodule, and it does not pass --no-verify on to that push.
// With check, git looks for each submodule commit that the push
// references. It fetches a missing commit from the promisor remote of
// a submodule that is a partial clone. Each of these commands reads
// the git config of the submodule, which the tools do not read, and
// that config can name a credential helper. The caller pushes each
// new submodule commit with a git_push call of its own, before it
// pushes the commit that references it.
//
// # Worktrees
//
// git_worktree_add and git_worktree_remove work on the linked
// worktrees of a main checkout. The main checkout is the directory
// that holds the common git directory of the repository, and that git
// directory must have the name .git. The tools therefore refuse a bare
// repository, a submodule, and a repository of git init
// --separate-git-dir. The repo input names the main checkout or one of
// its linked worktrees.
//
// The path input must name a directory directly inside .worktrees or
// .claude/worktrees of the main checkout. A relative path starts at
// the main checkout. The tools refuse a path with a .. segment, a
// worktree with the name .git in any case, and a path that passes
// through a symbolic link below the main checkout. git follows a link
// in a path, so such a link can lead git to write a worktree outside
// the main checkout, or to delete another directory. An absolute path
// can reach the main checkout through a link above it, such as /tmp on
// macOS.
//
// The tools also refuse a main checkout inside a git directory, as the
// Working Tree section describes for a working tree. The path of the
// call, the common git directory, and the worktree must lie under an
// --allow-dir.
//
// git_worktree_add checks out an existing branch, creates a branch at
// a start commit, or checks out a start commit on a detached HEAD. It
// never moves a branch that exists. The tool refuses a branch to check
// out that is not a local branch. git checks out a tag or a commit of
// that name on a detached HEAD, and it creates a new branch for a name
// that only a remote has. git_worktree_remove deletes the
// files and the git directory of the worktree, and it keeps the branch
// of the worktree. Without force, git refuses to remove a worktree
// that holds changes or untracked files.
//
// Both tools take the flock on mcp-git.lock in the common git
// directory, as git_fetch does.
//
// # Checkouts
//
// The main checkout of the shared clone is the destination itself. A
// new clone takes --no-checkout, so its main checkout does not hold a
// file of the repository. git_clone never writes the files of the main
// checkout of an existing clone. A sparse call without a depth makes a
// partial clone with --filter=blob:none.
//
// A clone of an empty repository does not hold a commit, so git_clone
// does not make a checkout. The call succeeds, and the result says
// that the repository is empty. A later call on that destination fails at the
// fetch until the repository holds a commit.
//
// Each call fetches from origin the branch or the tag that it names,
// or the HEAD of the remote when it names neither, into
// refs/mcp-git/fetched. The fetch takes --no-prune, because git
// otherwise deletes that ref when fetch.prune is set. The call reads
// the commit from that ref, and it peels an annotated tag. Only
// git_clone writes the ref, under the flock of the destination.
// FETCH_HEAD does not serve, because git_fetch and git in Bash write
// it too. After the fetch, the call runs git worktree prune, so a
// checkout directory that someone deleted does not block its name.
//
// A call takes its depth only when the clone is shallow, so it does
// not make a full clone shallow for the other callers. A call without
// a depth gets the full history. When an earlier call made the clone
// shallow, the fetch takes --unshallow, and the clone is then full for
// every caller. That fetch downloads the rest of the history, so in a
// large repository it can exceed --timeout. The clone then remains
// shallow, and the error tells the caller to pass a larger
// timeout_seconds or a depth. git does not resume the download, so a
// retry starts it from the beginning.
//
// The download of a new clone can also exceed --timeout. git then
// deletes the new clone. The error tells the caller to pass a larger
// timeout_seconds, or a depth when the call has none.
//
// A call with a depth does not shorten the history of a checkout. All
// checkouts of a shallow clone share one shallow file, which lists the
// commits where the history ends. git fetch --depth also ends the
// history at commits whose parents the clone already holds. After the
// fetch, git_clone therefore removes those commits from the file. The
// history of a checkout can then be longer than the depth of its call.
//
// The checkout of a caller is a linked worktree at
// <dest>/.worktrees/<checkout>. The checkout input names it, and it
// must be one path segment that does not start with '-' or '.'. A call
// that omits the input gets a new checkout with a random name of
// lowercase letters and digits. The server makes the name because one
// server serves every agent of a session and cannot tell them apart.
// The result names the checkout, its absolute path, and its commit. A
// caller passes the name on a later call to move that checkout. No
// call moves a checkout of another name. A caller removes a checkout
// that it no longer needs with git_worktree_remove.
//
// A call refuses a sparse path that names a file or a submodule of the
// fetched commit, before it adds or moves a checkout. git
// sparse-checkout set refuses such a path only when the index holds
// it, and the index of a new checkout is empty.
//
// git_clone adds a missing checkout with git worktree add
// --no-checkout --detach, with the checks of git_worktree_add. It then
// runs git sparse-checkout set for a call with sparse or sparse_paths.
// For any other call, it runs git sparse-checkout disable, because git
// worktree add copies the sparse settings of the main checkout. Last,
// it writes the files with git reset --hard. When a step after the
// worktree add fails, git_clone removes the checkout, and the error
// says so. When the removal fails too, the error says that the
// checkout is left.
//
// git_clone moves an existing checkout to the commit on a detached
// HEAD. It refuses a checkout whose tracked files hold uncommitted
// changes. It also refuses a directory that is not the linked
// worktree of the clone at that path. In a plain directory, or in a
// copy of another checkout, git acts on another HEAD. A call with
// sparse or sparse_paths then sets the sparse checkout, and any other
// call keeps the settings of the checkout. When git cannot set the
// sparse checkout, the checkout remains at the new commit, and the
// error says so.
//
// Each of these commands takes the credential helper of GH_TOKEN and
// the options that turn off hooks and config commands. Before the
// first command in a checkout, git_clone reads the config there and
// refuses the keys that the Config Commands section lists. The
// commands of a checkout run under the flock on mcp-git.lock.
//
// # Limits
//
// The tools read the git config before git reads it. A caller that
// changes the config between the two reads can define a hook, or set
// a key that the tools refuse. Git then runs the command, or it
// applies the key. The options for the fixed keys, the transport
// limit, the working tree, and the refspec of a push still hold,
// because git applies them itself.
//
// The tools also check each path before git opens it, and git follows
// a symbolic link in a path. A caller can replace a directory on the
// path of the working tree with a symbolic link between the check and
// the git command. Git then writes the working tree where the link
// points, which can lie outside every --allow-dir. A link on the path
// of a worktree leads git_worktree_add to write the worktree where the
// link points, and it leads git_worktree_remove to delete the files
// there.
//
// The tools recognize a git directory with a name other than .git
// only by its HEAD, objects, refs, and commondir entries. The command
// git init --separate-git-dir creates such a git directory. A caller
// that can write that git directory can move these entries aside, and
// the tools then allow a working tree inside it.
//
// git_clone lists the hooks of a new clone outside every repository.
// A conditional include of the global config can therefore define a
// hook for the new clone alone, and git runs that hook.
//
// A caller that writes the git config of the destination during the
// clone can also define a hook, or set a key that git_clone refuses
// later. Git then runs the command, or it applies the key. A key under
// http can point the connection that carries the token of GH_TOKEN at
// another server. git_clone reads the config of a checkout one time
// for all of its commands there, so a change to the config between
// those commands has the same effect. The working tree of each command
// in a checkout still holds, because git_clone passes --work-tree. The
// fetch of git_clone has the limits of git_fetch.
//
// git_clone restores the history of the other checkouts after a fetch
// with a depth, not in the same step. A git command that runs in
// another checkout between the two steps can see a shorter history. The
// history also remains shorter when the server dies between them. A
// call without a depth then fetches the full history.
//
// A filter program of the global config reads keys of its own from
// the config of the repository. The server cannot know the keys of
// every filter program, so git_pull refuses only the keys of git-lfs
// that run a command or name where git-lfs writes. git-lfs still
// reads its other keys. Another filter program still reads every key
// of its own.
//
// # Flags
//
//   - --allow-dir: restrict repository and destination paths to
//     subdirectories of this path (repeatable; if omitted, all paths
//     are allowed)
//   - --allow-insecure: permit unencrypted URL schemes (http, git)
//   - --timeout: timeout of a single tool call (default 10m, and 0
//     disables). The timeout_seconds input of a call overrides it.
//     The timeout includes the wait for the flock of another call.
//
// The server resolves the symbolic links of each --allow-dir when it
// starts, and it resolves the links of each path that it checks. An
// --allow-dir with a symbolic link on its path, such as /tmp/git on
// macOS, therefore allows the paths under the directory that the
// link leads to. The --allow-dir can name a directory that does not
// exist when the server starts. It can also pass through a symbolic
// link whose target does not exist. It then names the same directory
// before and after someone creates that target.
//
// The server reads an absolute --allow-dir one element at a time, as
// the OS reads a path. A .. after a symbolic link therefore leads to
// the parent of the directory that the link leads to, whether or not
// that directory or the elements after the .. exist. A .. after an
// element that does not exist drops that element. The tools drop the
// element before each .. of a path as text, so the same spelling might
// name another directory in a tool call.
//
// The server reads a relative --allow-dir, such as repos or a single
// dot, against its working directory when it starts. It reads the
// value as the tools read a relative path, with the rules of
// [filepath.Abs] in the Go standard library. The value therefore starts
// from $PWD when $PWD names the working directory. Each .. in the
// value drops the element before it as text, also when that element
// is a symbolic link.
//
// The server exits with an error when it starts with an empty
// --allow-dir. It also exits when it cannot find its working
// directory for a relative --allow-dir, as happens after someone
// deletes that directory.
//
// When a command that contacts a remote or changes a repository exceeds
// --timeout, the server sends SIGTERM to git. git then removes its
// lock files, such as the shallow.lock file that it holds during the
// fetch of a shallow clone. A lock file that git leaves behind makes
// later calls on the repository fail. The server kills git when it
// still runs after a grace period.
//
// When --timeout expires during the wait for a flock, the call returns
// an error that says that another call holds the lock of the
// repository. The error names the lock file.
//
// After a failure, git_pull aborts a rebase that did not finish, and
// git_clone removes a new checkout that it could not fill. Each of
// these cleanups has a deadline of its own, which is 30 seconds. A
// cleanup after a timeout therefore extends the call past --timeout.
// The deadline of the removal includes the wait for the flock on
// mcp-git.lock.
//
// # Environment
//
//   - GH_TOKEN: when set, configures a git credential helper that
//     authenticates HTTPS requests to github.com using this token.
//     This enables cloning, fetching, pulling, and pushing private
//     repositories. Every tool gives the helper to each https
//     connection to github.com after git applies the URL rewrites of
//     the git config. For a push, those connections include the
//     connection to each push URL of the remote that names github.com
//     over https. They include the fetches of the blobs that a checkout
//     of a partial clone lacks. The credential helpers of the config
//     files still answer for every other host.
//   - GIT_DIR, GIT_WORK_TREE, and the other variables that point git
//     at one repository: the server removes them from the environment
//     of its git commands. With GIT_DIR set, git acts on the
//     repository that the variable names, whatever path the command
//     gives. Without the variables, every tool acts on the repository
//     at the path of its call. git sets some of the variables for
//     each command that it starts, such as a hook, and a server that
//     the command starts inherits them. git rev-parse
//     --local-env-vars prints the variables. The server keeps two
//     variables of that list, GIT_CONFIG_PARAMETERS and
//     GIT_CONFIG_COUNT. They pass config to every git command, and
//     they name no repository.
//   - GIT_REFERENCE_BACKEND: the server removes this variable as well,
//     although git 2.56 leaves it out of the output of git rev-parse
//     --local-env-vars. The variable names a ref store, and git reads
//     HEAD and every ref from that store, whatever path the command
//     gives.
//   - GIT_CONFIG: the server removes this variable as well. With the
//     variable set, a git config command without a file option reads
//     only the file that the variable names. Every other git command
//     ignores the variable. The tools read the git config of a
//     repository with git config. Without the variable, they read the
//     config files that a fetch, a pull, and a push read.
package main
