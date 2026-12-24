// Package usage reads the CPU time and the peak memory that the kernel
// counted for this process and for its child processes.
//
// The numbers come from getrusage. The CPU time of a process also covers
// each program that the process ran before an exec replaced it, such as
// a wrapper script that ends in exec.
//
// The peak of the child processes is the peak of the largest child, not
// a sum. On Linux, a child starts with the peak of the process that
// started it, and the exec does not reset that value. A child that needs
// less memory than this process therefore shows about the peak of this
// process. The peak of this process does not have that error, because
// [Self] reads it from /proc on Linux.
package usage
