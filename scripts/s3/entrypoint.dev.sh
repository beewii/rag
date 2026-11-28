#!/bin/sh
# Local development only (compose service s3): fills the documents bucket
# with the fictional samples of scripts/samples/s3, then starts versitygw. A
# directory below the posix root is a bucket; the volume keeps it across
# restarts. Each version of the samples is copied once, without replacing a
# file already there, so a bucket changed by hand keeps its changes; the
# marker lives outside the bucket.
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
root=/data/root
marker=/data/.samples-v2
mkdir -p "$root/documents" /data/versions
if [ ! -f "$marker" ]; then
	copy_missing "$root/documents"
	touch "$marker"
fi
exec versitygw --quiet posix --versioning-dir /data/versions "$root"
