#!/usr/bin/env python3
# Ported from crashlite dartsym/scripts/gen_stack.py @7ce0ebf (author: Hugo). MIT, see LICENSE.
"""Emit a synthetic Dart non-symbolic stack trace with N addresses spread over
_kDartSnapshotText. Usage: gen_stack.py <os> <text_vaddr_hex> <text_size_hex> <n> <seed>"""
import random, sys
os_, text, size, n, seed = sys.argv[1], int(sys.argv[2], 16), int(sys.argv[3], 16), int(sys.argv[4]), int(sys.argv[5])
rnd = random.Random(seed)
dso = 0x7b5d2a0000
print("*** *** *** *** *** *** *** *** *** *** *** *** *** *** *** ***")
print("pid: 1, tid: 2, name 1.ui")
print(f"os: {os_} arch: arm64 comp: yes sim: no")
print(f"isolate_dso_base: {dso:x}, vm_dso_base: 0")
print(f"isolate_instructions: {dso + text:x}, vm_instructions: 0")
for i in range(n):
    off = rnd.randrange(0, size) | 3  # VM prints return-address-1 (odd)
    print(f"    #{i:02d} abs {dso + text + off:016x} virt {text + off:016x} _kDartSnapshotText+0x{off:x}")
