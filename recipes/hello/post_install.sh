#!/bin/bash
# post_install hook -- run after hello is installed.
# Hooks are archived into the .scb under .scrab/ and replayed on the target
# system by scrab (inside a chroot when installing as root).

echo "hello installed: $(hello --version 2>/dev/null | head -1 || echo 'binary not runnable here')"
