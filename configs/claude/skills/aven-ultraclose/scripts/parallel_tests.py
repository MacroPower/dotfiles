"""The parallel run of test_ultraclose.py and test_ultrareview.py.

Each test runs in a process of its own. script_command() gives the
command that starts a script from a cache of compiled scripts.

RunnerTest in test_ultraclose.py tests this module.
"""

import atexit
import os
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from collections import deque
from contextlib import suppress

# The count of test processes that a parallel run keeps running. Most
# tests of test_ultraclose.py wait for a lock or a timeout, so 8 of them
# use about 4 CPUs. The count does not follow the CPUs of the host,
# because other builds and test runs share the host.
WORKERS = 8
# The environment variable that marks each test process of a parallel
# run. A marked process refuses to start a parallel run of its own. So a
# fault that sends a test process into run_parallel() ends that process
# and does not start the whole run again in each test.
CHILD = "AVEN_ULTRA_TEST_CHILD"
# The environment variable that names the cache of compiled scripts, so
# that the test processes of a parallel run share one cache.
COMPILED = "AVEN_ULTRA_TEST_COMPILED"
# The program that runs a script as `python3 SCRIPT ARGS` does. Python
# compiles a script on every start, and it caches the compiled form only
# of a module. The tests start the scripts thousands of times, and the
# compile takes about half of each start. So this program runs the
# script as a module. The first argument is the path of the script.
START = """\
import os, runpy, sys
script = sys.argv.pop(1)
sys.path.insert(0, os.path.dirname(script))
sys.dont_write_bytecode = False
name = os.path.splitext(os.path.basename(script))[0]
runpy.run_module(name, run_name="__main__", alter_sys=True)
"""
# Each signal that stops a parallel run, with the signal that the run
# sends to the process group of each test that runs. A SIGHUP means that
# the terminal closed, so the tests get the SIGTERM that ends a command.
STOPS = {
    signal.SIGINT: signal.SIGINT,
    signal.SIGTERM: signal.SIGTERM,
    signal.SIGHUP: signal.SIGTERM,
}
# The seconds that a stopped run waits for the process groups of its
# tests to end. The run then kills each group that is left with SIGKILL.
STOP_WAIT = 20
# The count of skips in the last line that unittest prints for a run.
SKIPS = re.compile(r"^(?:OK|FAILED) \(.*?\bskipped=(\d+)", re.MULTILINE)


def suite_tests(suite):
    """Each test of a test suite and of the suites inside it."""
    for item in suite:
        if isinstance(item, unittest.TestSuite):
            yield from suite_tests(item)
        else:
            yield item


def parallel_names(module, first=()):
    """The name of each test of a module, in the order of a parallel run.

    first holds the test classes that start first, in their order. Name
    the classes with the slowest tests there, so that no slow test runs
    alone at the end of the run. unittest.main() takes each name as an
    argument.
    """

    def start_order(test):
        ranks = (n for n, cls in enumerate(first) if isinstance(test, cls))
        return next(ranks, len(first))

    suite = unittest.defaultTestLoader.loadTestsFromModule(module)
    return [
        test.id().removeprefix(f"{module.__name__}.")
        for test in sorted(suite_tests(suite), key=start_order)
    ]


def run_parallel(module, first=()):
    """Run each test of a module in a process of its own.

    WORKERS processes run at the same time. Each process runs the file of
    the module with the name of one test as its argument. The run prints
    the output of each test that fails, and it ends with a summary line.
    Return the exit status of the run, which is 1 when a test failed.
    parallel_names() describes first.

    A SIGINT, a SIGTERM, or a SIGHUP stops the run. The exit status is
    then 128 plus the number of the signal, such as 130 for SIGINT and
    143 for SIGTERM. The run starts no more tests, and it sends the
    signal of STOPS to the process group of each test that runs. It waits
    for those groups to end, for STOP_WAIT seconds at most or until a
    second signal arrives. Then it kills each group that is left with
    SIGKILL. The summary counts only the tests that finished before the
    first signal. A signal that the caller ignores remains ignored, as in
    a serial run.

    An error that ends the run, such as a fork that fails, stops the
    tests that run in the same way, with SIGTERM. The error then reaches
    the caller. A reader that closes the standard error of the run, such
    as head, does not end the run, and the run still returns its status.

    The run marks each test process with CHILD in its environment. In a
    marked process, the run does not start any test. It prints an error
    and returns 2.
    """
    if CHILD in os.environ:
        print(
            f"error: {CHILD} is set, so this process is a test process of a"
            " parallel run, and it does not start a parallel run of its own."
            " Name the tests to run them in this process.",
            file=sys.stderr,
        )
        return 2
    began = time.monotonic()
    waiting = deque(parallel_names(module, first))
    # The test processes share the cache that this process creates.
    compiled_dir()
    # The name and the output file of the test of each process.
    running = {}
    # Each signal of STOPS that arrived, in order.
    stops = []
    # The handler appends the signal to stops and returns. So a signal
    # cannot end the run between the start of a test and the record of
    # its process.
    old = {}
    for sig in STOPS:
        if signal.getsignal(sig) != signal.SIG_IGN:
            old[sig] = signal.signal(sig, lambda signum, frame: stops.append(signum))
    try:
        ran, failed, skipped = run_tests(module, waiting, running, stops)
    finally:
        # A signal or an error can end run_tests() while tests run. Each
        # test runs in a process group of its own, so the end of the run
        # does not end the test. The run stops the tests itself.
        stop_tests(running, stops)
        for process, (_, output) in running.items():
            process.wait()
            output.close()
        for sig, handler in old.items():
            if handler is not None:
                signal.signal(sig, handler)
    report(
        f"Ran {ran} tests in {time.monotonic() - began:.1f}s,"
        f" {failed} failed, {skipped} skipped"
    )
    if stops:
        return 128 + stops[0]
    return 1 if failed else 0


def run_tests(module, waiting, running, stops):
    """Run the waiting tests of a parallel run until a signal arrives.

    The run takes each test from waiting. For each process that runs,
    running holds the name and the output file of its test. Print the
    output of each test that fails. Return the counts of the tests that
    ran, failed, and skipped.
    """
    ran = failed = skipped = 0
    while (waiting or running) and not stops:
        while waiting and len(running) < WORKERS and not stops:
            name = waiting.popleft()
            # A process that a test leaves behind can hold the output of
            # the test open. So the run writes the output to a file and
            # not to a pipe that the run reads to its end.
            output = tempfile.TemporaryFile("w+", errors="replace")
            # In a process group of its own, a test does not get the
            # SIGINT of a Ctrl+C in the terminal. The run sends it one.
            process = subprocess.Popen(
                script_command(module.__file__, name),
                env={**os.environ, CHILD: "1"},
                stdin=subprocess.DEVNULL,
                stdout=output,
                stderr=output,
                process_group=0,
            )
            running[process] = name, output
        time.sleep(0.01)
        for process in [p for p in running if p.poll() is not None]:
            name, output = running.pop(process)
            with output:
                output.seek(0)
                text = output.read()
            ran += 1
            skips = SKIPS.findall(text)
            skipped += int(skips[-1]) if skips else 0
            if process.returncode:
                failed += 1
                # A process that a signal ended might print nothing, so
                # the run names the test itself.
                report(f"{name} ended with status {process.returncode}:\n{text}")
    return ran, failed, skipped


def report(text):
    """Print a line of a parallel run to its standard error.

    When the reader of the standard error has exited, such as a head
    that read its lines, the run drops the rest of its output.
    """
    try:
        print(text, file=sys.stderr, flush=True)
    except OSError:
        # The standard error now writes to /dev/null. So the later lines
        # and the flush at exit do not fail.
        null = os.open(os.devnull, os.O_WRONLY)
        os.dup2(null, sys.stderr.fileno())
        os.close(null)


def stop_tests(running, stops):
    """Stop the process group of each test of a parallel run that runs.

    Send each group the signal of STOPS for the first signal of stops, or
    SIGTERM when no signal arrived, as when an error ends the run. Wait
    for the groups to end, for STOP_WAIT seconds at most or until another
    signal arrives. Then kill each group that is left with SIGKILL.
    """
    if not running:
        return
    # The count of signals that the wait allows. A signal beyond it ends
    # the wait.
    allowed = min(len(stops), 1)
    sig = STOPS[stops[0]] if stops else signal.SIGTERM

    def signal_group(process, sig):
        # The group of a test that ended after the last poll might not exist.
        with suppress(ProcessLookupError, PermissionError):
            os.killpg(process.pid, sig)

    def left():
        # A group ends when its test process and each process that the
        # test started in the group end. A group keeps its ID while a
        # process of the group runs, so no new process takes that ID.
        groups = []
        for process in running:
            if process.poll() is None:
                groups.append(process)
                continue
            with suppress(ProcessLookupError, PermissionError):
                os.killpg(process.pid, 0)
                groups.append(process)
        return groups

    for process in running:
        signal_group(process, sig)
    deadline = time.monotonic() + STOP_WAIT
    while left() and len(stops) <= allowed and time.monotonic() < deadline:
        time.sleep(0.01)
    for process in left():
        signal_group(process, signal.SIGKILL)


def main(module, first=()):
    """Run the tests of a module, as its __main__ block does.

    Without an argument, run_parallel() runs every test. With an
    argument, such as the name of a test or a flag, unittest.main() reads
    the arguments and runs the tests in this process.
    """
    if sys.argv[1:]:
        unittest.main(module)
    else:
        sys.exit(run_parallel(module, first))


def compiled_dir():
    """The directory that caches the compiled scripts of this run.

    The first call creates the directory and names it in the environment,
    so that each process that this process starts uses the same one. The
    process that created the directory removes it at its exit.
    """
    if COMPILED not in os.environ:
        path = tempfile.mkdtemp(prefix="aven-ultra-compiled-")
        atexit.register(shutil.rmtree, path, ignore_errors=True)
        os.environ[COMPILED] = path
    return os.environ[COMPILED]


def cached_python(program, *args):
    """The command that runs a Python program from the compile cache.

    The program is the text for the -c option of Python. The -P option
    keeps the working directory off the import path.
    """
    cache = f"pycache_prefix={compiled_dir()}"
    return [sys.executable, "-P", "-X", cache, "-c", program, *args]


def script_command(script, *args):
    """The command that runs a script with the arguments, for subprocess."""
    return cached_python(START, str(script), *args)
