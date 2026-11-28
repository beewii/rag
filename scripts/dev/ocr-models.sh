#!/usr/bin/env bash
# Downloads the models of the indecis-ocr release go.mod pins, checks them
# against its SHA256SUMS and unpacks them into the directory given, then sets
# RAG_OCR_MODELS in .env when it is empty or missing, and says so otherwise.
# The repository is private: gh needs an account that reads
# beewii/indecis-ocr. A complete, checked directory is left as it is.
set -euo pipefail
version=$(go list -m -f '{{.Version}}' github.com/beewii/indecis-ocr)
archive="indecis-ocr-models-${version}.tar.gz"
mkdir -p "$1"
# RAG_OCR_MODELS must be absolute, and .env holds it single-quoted, which
# bash and Docker Compose both read literally.
dir=$(cd "$1" && pwd)
case "$dir" in
*"'"*)
	echo "the models directory must not contain a single quote: ${dir}" >&2
	exit 1
	;;
esac
assignment="RAG_OCR_MODELS='${dir}'"
if [ -f "$dir/SHA256SUMS" ] && [ -d "$dir/det" ] && [ -d "$dir/rec" ] && (cd "$dir" && sha256sum --quiet -c SHA256SUMS); then
	echo "OCR models ${version} already in ${dir}"
else
	gh release download "$version" -R beewii/indecis-ocr -D "$dir" --clobber -p "$archive" -p lm.bin -p SHA256SUMS
	(cd "$dir" && sha256sum --quiet -c SHA256SUMS && tar xzf "$archive")
	echo "OCR models ${version} unpacked into ${dir}"
fi
if [ ! -f .env ]; then
	echo "no .env yet: add ${assignment} to it"
elif grep -qE '^RAG_OCR_MODELS=$' .env; then
	# The line is rewritten in place, without sed, so that no character of
	# the path is read as part of an expression.
	updated=$(mktemp)
	while IFS= read -r line || [ -n "$line" ]; do
		if [ "$line" = "RAG_OCR_MODELS=" ]; then
			printf '%s\n' "$assignment"
		else
			printf '%s\n' "$line"
		fi
	done <.env >"$updated"
	cat "$updated" >.env
	rm -f "$updated"
	echo "RAG_OCR_MODELS set in .env; make dev reads it at the next restart"
elif ! grep -qE '^[[:space:]]*(export[[:space:]]+)?RAG_OCR_MODELS=' .env; then
	printf '\n%s\n' "$assignment" >>.env
	echo "RAG_OCR_MODELS added to .env; make dev reads it at the next restart"
elif ! grep -qxF "$assignment" .env && ! grep -qxF "RAG_OCR_MODELS=${dir}" .env; then
	echo "RAG_OCR_MODELS in .env names another directory: set ${assignment} to use these models"
fi
