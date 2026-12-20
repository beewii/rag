#!/usr/bin/env bash
# Builds the compact embedding model indecis-serve should load in
# production, into the directory given: the pinned Hugging Face revision,
# checked against model.sha256, reduced by `indecis compact
# -int8-embeddings` of a pinned indecis release. The raw model is decoded
# to float32 at load time and holds about 510 MB; the compact one is
# memory-mapped and holds about 30 MB, for the same retrieval quality.
#
# Writes <name>.tar.gz, the files of the model at its root, and
# <name>.tar.gz.sha256. The archive is reproducible: same pins, same bytes.
set -euo pipefail

INDECIS_VERSION=${INDECIS_VERSION:-0.15.0}
INDECIS_SHA256=${INDECIS_SHA256:-eecc4edd6242f4cba59e027f707c1d51f597b80a29d1e1b2f2921607e3d2d10a}
MODEL_REPOSITORY=${MODEL_REPOSITORY:-hotchpotch/bekko-embedding-v1-a25m}
MODEL_REVISION=${MODEL_REVISION:-44f0b8af0f487acd0ccf1a7cb7ae7a29a6dfc09c}
name="${MODEL_REPOSITORY##*/}-compact"

[ $# -eq 1 ] || {
	echo "usage: $0 <output directory>" >&2
	exit 1
}
sums="$(cd "$(dirname "$0")" && pwd)/model.sha256"
mkdir -p "$1"
out=$(cd "$1" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"

curl -fsSL -o indecis.tar.gz "https://github.com/bornholm/indecis/releases/download/v${INDECIS_VERSION}/indecis_${INDECIS_VERSION}_linux_amd64.tar.gz"
echo "${INDECIS_SHA256}  indecis.tar.gz" | sha256sum --quiet -c -
tar xzf indecis.tar.gz indecis

# Only the sentence-transformers files indecis reads. The directory bears
# the name of the model: indecis records it as the backbone.
raw="${MODEL_REPOSITORY##*/}"
mkdir -p "$raw/1_Pooling"
cut -d' ' -f3 "$sums" | while read -r file; do
	curl -fsSL -o "$raw/${file}" "https://huggingface.co/${MODEL_REPOSITORY}/resolve/${MODEL_REVISION}/${file}"
done
(cd "$raw" && sha256sum --quiet -c "$sums")

./indecis compact -model "$raw" -out compact -int8-embeddings

# Sorted names, no owner, no date, fixed modes: the archive depends on
# the content of its files only.
tar --sort=name --mode=u=rwX,go=rX --owner=0 --group=0 --numeric-owner --mtime=@0 -C compact -cf - . | gzip -n >"$out/$name.tar.gz"
(cd "$out" && sha256sum "$name.tar.gz" >"$name.tar.gz.sha256")
echo "compact model written to $out/$name.tar.gz"
