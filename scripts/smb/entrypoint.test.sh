#!/bin/sh
# Lays out the shares of smb.test.conf, then starts the entrypoint of the
# image. noread holds a file the test account may not read, noaccess a
# directory it may not list, and links a link that leads out of it. The
# target of that link has an odd length: the client library fails on the
# answer that reports an even one, and the tests need it to follow the link.
set -eu
mkdir -p /shared/docs/noread /shared/docs/noaccess /shared/docs/links /shared/docs/beyond /shared/closed
chmod 0777 /shared/docs
printf 'locked\n' > /shared/docs/noread/locked.txt
chmod 0000 /shared/docs/noread/locked.txt
printf 'hidden\n' > /shared/docs/noaccess/hidden.txt
chmod 0700 /shared/docs/noaccess
printf 'inside\n' > /shared/docs/links/inside.txt
printf 'beyond\n' > /shared/docs/beyond/visible.txt
ln -s ../beyond /shared/docs/links/escape
exec /usr/bin/samba.sh
