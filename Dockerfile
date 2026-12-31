# Stage 1: Build Svelte 5 SPA (runs on the build machine's own architecture)
FROM --platform=$BUILDPLATFORM node:22-alpine@sha256:83d923b3c7447fd998cbada9d918d67f64efc7375a104f4ce681f0e8cd496400 AS ui-builder
WORKDIR /src/frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci
COPY frontend/ ./
RUN npm run build

# Stage 2: Compile static single-binary Go server with embedded UI
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:5f45016684b61f62471a0fb44e9f5db16a4583df2cd2897c8e601123415c124d AS go-builder
ARG TARGETOS
ARG TARGETARCH
ARG VERSION
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY version.txt ./
COPY --from=ui-builder /src/internal/web/dist ./internal/web/dist
RUN VER="${VERSION:-$(cat version.txt | tr -d '\n\r ')}" && \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -trimpath \
      -ldflags="-s -w -X github.com/vibarr/vibarr/internal/config.Version=${VER}" \
      -o /out/vibarr ./cmd/vibarr

# Stage 3: Minimal glibc non-root runtime with Multi-GPU support (NVIDIA NVENC + Intel QSV / AMD VAAPI)
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
ARG TARGETARCH
# 7zip, unar and par2 are optional fallbacks for archives the built-in unpacker
# and repair engine cannot handle; lightweight shared libs allow the optional
# on-demand Desktop Mode Chromium browser to run if the owner clicks Install.
# unar's packages are unpacked by hand: installed through apt they pull in a
# compiler toolchain, Perl and Graphviz only so the GNUstep runtime can ask
# dpkg-architecture for the library folder name; a two-line script answers that.
# The build extracts a real RAR4 archive to prove unar still works.
RUN --mount=type=bind,source=internal/unpack/testdata/single/stored4.rar,target=/tmp/unar-probe.rar \
    apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      ca-certificates tzdata tini ffmpeg gosu curl libva2 libva-drm2 mesa-va-drivers \
      7zip par2 \
      libicu76 libobjc4 libwavpack1 libxslt1.1 libxml2 libffi8 libgnutls30t64 libavahi-client3 \
      libnss3 libnspr4 libatk1.0-0 libatk-bridge2.0-0 libcups2 libdrm2 \
      libxkbcommon0 libxcomposite1 libxdamage1 libxfixes3 libxrandr2 \
      libgbm1 libpango-1.0-0 libcairo2 libxshmfence1 fonts-liberation && \
    (DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends libasound2t64 || \
     DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends libasound2 || true) && \
    if [ "$TARGETARCH" = "amd64" ]; then \
      DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends intel-media-va-driver i965-va-driver || true; \
    fi && \
    mkdir -p /tmp/unar/root && cd /tmp/unar && \
    apt-get download unar libgnustep-base1.31 gnustep-base-common gnustep-common && \
    for deb in *.deb; do dpkg-deb -x "$deb" root; done && \
    find root/usr/share/doc -type f ! -name copyright -delete && \
    rm -rf root/usr/share/man root/usr/share/lintian && \
    cp -a root/. / && cd / && rm -rf /tmp/unar && ldconfig && \
    multiarch="$(basename "$(dirname "$(ldconfig -p | awk '/libgnustep-base\.so/ { print $NF; exit }')")")" && \
    printf '#!/bin/sh\necho %s\n' "$multiarch" > /usr/bin/dpkg-architecture && \
    chmod 755 /usr/bin/dpkg-architecture && \
    if ldd /usr/bin/unar | grep 'not found'; then echo "unar cannot load a library" >&2; exit 1; fi && \
    unar -quiet -no-directory -output-directory /tmp/unar-probe /tmp/unar-probe.rar && \
    [ -n "$(ls -A /tmp/unar-probe)" ] && rm -rf /tmp/unar-probe && \
    apt-get clean && rm -rf /var/lib/apt/lists/* /var/log/apt /var/log/dpkg.log && \
    groupadd -g 1000 vibarr && \
    useradd -u 1000 -g vibarr -m -s /usr/sbin/nologin vibarr && \
    mkdir -p /config /data && \
    chown -R 1000:1000 /config /data && \
    find / -xdev -perm /6000 -type f ! -path /usr/sbin/gosu ! -path /usr/bin/gosu -exec chmod a-s {} +

COPY --from=go-builder /out/vibarr /usr/local/bin/vibarr
COPY --chmod=755 scripts/entrypoint.sh /entrypoint.sh
COPY LICENSE THIRD_PARTY_NOTICES.txt /usr/share/doc/vibarr/

ENV TZ=UTC \
    PUID=1000 \
    PGID=1000 \
    UMASK=002 \
    VIBARR_CONFIG_DIR=/config \
    NVIDIA_VISIBLE_DEVICES=all \
    NVIDIA_DRIVER_CAPABILITIES=compute,video,utility

EXPOSE 9705

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["sh", "-c", "curl -fsS \"http://127.0.0.1:${VIBARR_PORT:-9705}/api/v1/health\""]

ENTRYPOINT ["/usr/bin/tini", "--", "/entrypoint.sh"]
