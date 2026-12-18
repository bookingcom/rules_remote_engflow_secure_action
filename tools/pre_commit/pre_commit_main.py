"""Entry point for the //tools/pre_commit:pre-commit py_binary.

pre-commit exposes a `main(argv=None)` function; call it with sys.argv[1:]
so the binary behaves identically to running `pre-commit` from a pip
install.
"""
from __future__ import annotations

import sys

from pre_commit.main import main


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
