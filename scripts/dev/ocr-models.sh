#!/usr/bin/env bash
# Downloads the models of the indecis-ocr release go.mod pins, checks them
# against its SHA256SUMS and unpacks them into the directory given, then sets
# RAG_OCR_MODELS in .env when it is empty. The repository is private: gh
# needs an account that reads beewii/indecis-ocr. A complete, checked
# directory is left as it is.
set -euo pipefail
dir=$1
version=$(go list -m -f '{{.Version}}' github.com/beewii/indecis-ocr)
archive="indecis-ocr-models-${version}.tar.gz"
mkdir -p "$dir"
if [ -f "$dir/SHA256SUMS" ] && [ -d "$dir/det" ] && [ -d "$dir/rec" ] && (cd "$dir" && sha256sum --quiet -c SHA256SUMS); then
	echo "OCR models ${version} already in ${dir}"
else
	gh release download "$version" -R beewii/indecis-ocr -D "$dir" --clobber -p "$archive" -p lm.bin -p SHA256SUMS
	(cd "$dir" && sha256sum --quiet -c SHA256SUMS && tar xzf "$archive")
	echo "OCR models ${version} unpacked into ${dir}"
fi
if [ -f .env ] && grep -qx 'RAG_OCR_MODELS=' .env; then
	sed -i "s|^RAG_OCR_MODELS=\$|RAG_OCR_MODELS=${dir}|" .env
	echo "RAG_OCR_MODELS set in .env; restart make dev to use it"
fi
