#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Answer a program's prompts on a real terminal, as a person at an SSH
session would:

    tests/tty-driver.py <script> -- <command>...

<script> is a file of steps, one per line:
    expect <regex>     wait (up to 120 s) until the output since the last
                       match matches <regex>
    send <text>        type <text> and Enter (an empty <text> is Enter alone)
Lines starting with # and empty lines are skipped. The command runs on a new
pseudo-terminal (docker exec -it sees a terminal, so /dev/tty in the container
is one too). The whole transcript goes to stdout; the exit status is the
command's, or 124 when an expect times out or the command ends first.
"""
import os
import pty
import re
import select
import signal
import sys
import time

TIMEOUT = 120


def main(argv):
    if len(argv) < 4 or argv[2] != "--":
        print(__doc__, file=sys.stderr)
        return 2
    steps = []
    with open(argv[1]) as f:
        for line in f:
            line = line.rstrip("\n")
            if not line.strip() or line.startswith("#"):
                continue
            verb, _, arg = line.partition(" ")
            if verb not in ("expect", "send"):
                print(f"tty-driver: bad step {line!r}", file=sys.stderr)
                return 2
            steps.append((verb, arg))
    pid, fd = pty.fork()
    if pid == 0:
        os.execvp(argv[3], argv[3:])
    transcript = b""
    seen = 0

    def read(deadline):
        nonlocal transcript
        while True:
            left = deadline - time.monotonic()
            if left <= 0:
                return False
            ready, _, _ = select.select([fd], [], [], min(left, 1.0))
            if ready:
                try:
                    chunk = os.read(fd, 65536)
                except OSError:
                    return None
                if not chunk:
                    return None
                transcript += chunk
                sys.stdout.buffer.write(chunk)
                sys.stdout.flush()
                return True

    status = 0
    for verb, arg in steps:
        if verb == "send":
            os.write(fd, arg.encode() + b"\r")
            continue
        pattern = re.compile(arg.encode())
        deadline = time.monotonic() + TIMEOUT
        while True:
            m = pattern.search(transcript, seen)
            if m:
                seen = m.end()
                break
            got = read(deadline)
            if got is False:
                print(f"\ntty-driver: timed out waiting for {arg!r}", file=sys.stderr)
                status = 124
                break
            if got is None:
                print(f"\ntty-driver: the command ended before {arg!r}", file=sys.stderr)
                status = 124
                break
        if status:
            break
    # the rest of the output, then the exit status
    deadline = time.monotonic() + TIMEOUT
    ended = False
    while status == 0:
        got = read(deadline)
        if got is None:
            ended = True
            break
        if got is False:
            print("\ntty-driver: the command did not end", file=sys.stderr)
            status = 124
    done, wait_status = os.waitpid(pid, os.WNOHANG)
    if done == 0:
        if not ended:
            os.kill(pid, signal.SIGKILL)
        _, wait_status = os.waitpid(pid, 0)
    if status:
        return status
    return os.waitstatus_to_exitcode(wait_status)


if __name__ == "__main__":
    sys.exit(main(sys.argv))
