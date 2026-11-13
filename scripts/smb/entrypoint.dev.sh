#!/bin/sh
# Local development only (compose service smb): fills the documents share
# with the fictional samples of scripts/samples/smb, then starts the
# entrypoint of the image. The volume keeps the share across restarts. Each
# version of the samples is copied once, without replacing a file already
# there; the marker lives outside the share.
set -eu
# copy_missing copies each file of /samples into $1 unless a file of that
# name is already there. A failed copy stops the entrypoint before the
# marker is written, so the next start tries again.
copy_missing() {
	(cd /samples && find . -type f -exec sh -c '
		set -eu
		dest=$1; shift
		for file; do
			[ -e "$dest/$file" ] && continue
			mkdir -p "$dest/$(dirname "$file")"
			cp "$file" "$dest/$file"
		done' sh "$1" {} +)
}
share=/shared/documents
marker=/shared/.samples-v2
mkdir -p "$share"
if [ ! -f "$marker" ]; then
	copy_missing "$share"
	chmod -R a+rwX "$share"
	touch "$marker"
fi
exec /usr/bin/samba.sh
