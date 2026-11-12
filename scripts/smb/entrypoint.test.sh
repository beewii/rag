#!/bin/sh
# Lays out the shares of smb.test.conf, then starts the entrypoint of the
# image. noread holds a file the test account may not read, and noaccess a
# directory it may not list.
set -eu
mkdir -p /shared/docs/noread /shared/docs/noaccess /shared/closed
chmod 0777 /shared/docs
printf 'locked\n' > /shared/docs/noread/locked.txt
chmod 0000 /shared/docs/noread/locked.txt
printf 'hidden\n' > /shared/docs/noaccess/hidden.txt
chmod 0700 /shared/docs/noaccess
exec /usr/bin/samba.sh
