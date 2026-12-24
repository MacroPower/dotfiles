// Package events records what hook-router decides, how long each tool
// call runs, and what each run of hook-router uses. It writes to a SQLite
// database for queries over many sessions.
//
// The database is separate from the session state of the state package,
// and nothing deletes its rows. An audit can therefore reach back
// further than the rotated log does. It can find the rules that stop
// the most calls and the rules that never match a call. It can also find
// the calls that run for the longest time and the hook events that cost
// the most CPU time.
//
// A record must never hold up a tool call. A write waits only briefly
// for the lock of another process, and then it returns an error. The
// caller drops the row in that case.
package events
