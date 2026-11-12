#!/bin/sh
# Lays out the shares of smb.test.conf, then starts the entrypoint of the
# image. noread holds a file the test account may not read, noaccess a
# directory it may not list, and links a link that leads out of it.
set -eu
mkdir -p /shared/docs/noread /shared/docs/noaccess /shared/docs/links /shared/docs/outside /shared/closed
chmod 0777 /shared/docs
printf 'locked\n' > /shared/docs/noread/locked.txt
chmod 0000 /shared/docs/noread/locked.txt
printf 'hidden\n' > /shared/docs/noaccess/hidden.txt
chmod 0700 /shared/docs/noaccess
printf 'inside\n' > /shared/docs/links/inside.txt
printf 'outside\n' > /shared/docs/outside/visible.txt
ln -s ../outside /shared/docs/links/escape
exec /usr/bin/samba.sh
