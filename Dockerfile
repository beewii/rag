FROM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS gomod

WORKDIR /src
COPY go.mod go.sum ./
# The replace target of the plugin SDK must exist before go mod download.
COPY pkg/pluginsdk/go.mod pkg/pluginsdk/go.sum ./pkg/pluginsdk/
RUN go mod download
COPY scripts/vendor-templui-assets.sh ./scripts/vendor-templui-assets.sh
RUN ./scripts/vendor-templui-assets.sh

FROM node:26.14.0-bookworm-slim@sha256:c54438ba7af5c051f986abcbd084d07111a0c442343f3c27941806a4dddcb57c AS assets

WORKDIR /src
COPY package.json package-lock.json ./
COPY scripts ./scripts
RUN npm ci
COPY assets/css/globals.css assets/css/beewii.css ./assets/css/
COPY --from=gomod /src/assets/css/templui ./assets/css/templui
COPY internal ./internal
COPY plugins ./plugins
RUN npm run assets:vendor && npm run css:build

FROM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build

WORKDIR /src
# Only the dependency files key these layers, so a source change keeps them.
COPY go.mod go.sum Makefile ./
COPY pkg/pluginsdk/go.mod pkg/pluginsdk/go.sum ./pkg/pluginsdk/
COPY --from=gomod /go/pkg/mod /go/pkg/mod
# As the Makefile sets it: the vector operations of OCR need Go's SIMD.
ENV GOEXPERIMENT=simd
RUN make tools/templ/bin/templ
# Same flags as the final build, which reuses this compilation.
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath std
# Only what the binary embeds and compiles, so a documentation change rebuilds nothing.
COPY assets ./assets
COPY cmd ./cmd
COPY internal ./internal
COPY pkg ./pkg
COPY --from=assets /src/assets/css/output.css ./assets/css/output.css
COPY --from=assets /src/assets/vendor/htmx.min.js ./assets/vendor/htmx.min.js
COPY --from=gomod /src/assets/js ./assets/js
RUN make generate

ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${BUILD_DATE}" \
    -o /out/rag \
    ./cmd/rag
# Without the experiment the build succeeds and OCR is only slower.
RUN go version -m /out/rag | grep -q 'GOEXPERIMENT=.*simd'
# After the server, so a plugin change keeps the layers above. Same flags as
# make plugin-%.
COPY plugins ./plugins
# Plugin templates are generated here, after the server layers.
RUN make generate
RUN set -e; mkdir -p /out/plugins; \
    for main in plugins/*/main.go; do \
        [ -e "$main" ] || continue; \
        name="${main#plugins/}"; name="${name%/main.go}"; \
        CGO_ENABLED=0 GOOS=linux go build -trimpath -o "/out/plugins/$name" "./plugins/$name"; \
    done

# poppler's pdftoppm renders the PDF pages OCR reads, and pdfinfo counts
# them. Both are copied with the libraries they link, except those of glibc
# and libstdc++, which the runtime image holds in the same Debian release,
# and with a fontconfig setup and DejaVu as the fallback for fonts a page
# does not embed.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS poppler

RUN apt-get update \
    && apt-get install -y --no-install-recommends poppler-utils fonts-dejavu-core \
    && rm -rf /var/lib/apt/lists/*
RUN set -eu; \
    mkdir -p /out/usr/bin /out/usr/share/fonts/truetype /out/etc; \
    for tool in pdftoppm pdfinfo; do \
        cp "/usr/bin/$tool" /out/usr/bin/; \
        ldd "/usr/bin/$tool" | awk '$3 ~ /^\// { print $3 }' | while read -r lib; do \
            case "$(basename "$lib")" in libc.so.*|libm.so.*|libgcc_s.so.*|libstdc++.so.*|ld-linux*) continue ;; esac; \
            dest="/out$(realpath "$(dirname "$lib")")"; \
            mkdir -p "$dest"; \
            cp -L "$lib" "$dest/"; \
        done; \
    done; \
    cp -rL /etc/fonts /out/etc/; \
    cp -r /usr/share/fonts/truetype/dejavu /out/usr/share/fonts/truetype/

FROM gcr.io/distroless/cc-debian13:nonroot@sha256:147226966a55b5d45e282d5c504872f2b0abcc2ef2a3a7eba44f8e175f872bdd

COPY --from=poppler /out/ /
COPY --from=build /out/rag /rag
# Root-owned and read-only: the nonroot user runs the plugins but cannot
# change them, which the plugin scan also requires.
COPY --from=build --chown=0:0 --chmod=0555 /out/plugins/ /plugins/
ENV RAG_PLUGINS_DIR=/plugins
# Conveyed object code carries its license and the plugin permission; the
# plugins carry the Apache-2.0 SDK code.
COPY LICENSE.md LICENSE-EXCEPTION /usr/share/doc/rag/
COPY pkg/pluginsdk/LICENSE /usr/share/doc/rag/pkg/pluginsdk/LICENSE
EXPOSE 8080 8443
USER nonroot:nonroot
ENTRYPOINT ["/rag"]
CMD ["serve"]
