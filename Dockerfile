# ── Builder Stage ─────────────────────────────────────────────────────────────
FROM ubuntu:24.04 AS builder

ENV DEBIAN_FRONTEND=noninteractive

# Copy pre-downloaded Go toolchain from local image
COPY --from=golang:1.24-bookworm /usr/local/go /usr/local/go
ENV PATH="/usr/local/go/bin:${PATH}"

# Install minimal build tools, CA certificates (for go mod HTTPS), and libopus dev
RUN apt-get update && apt-get install -y --no-install-recommends \
    build-essential \
    pkg-config \
    libopus-dev \
    ca-certificates \
    && rm -rf /var/lib/apt/lists/*

# Install local libdave headers & library
COPY dave/include/dave.h /usr/local/include/dave.h
COPY dave/lib/libdave.so /usr/local/lib/libdave.so
RUN mkdir -p /usr/local/lib/pkgconfig && \
    printf 'prefix=/usr/local\nexec_prefix=${prefix}\nlibdir=${exec_prefix}/lib\nincludedir=${prefix}/include\n\nName: dave\nDescription: Discord DAVE E2EE library\nVersion: 1.1.0\nLibs: -L${libdir} -ldave -Wl,-rpath,${libdir}\nCflags: -I${includedir}\n' > /usr/local/lib/pkgconfig/dave.pc && \
    ldconfig

ENV PKG_CONFIG_PATH="/usr/local/lib/pkgconfig"

WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .

# Compile meera-bot with CGO and libdave
RUN CGO_ENABLED=1 go build -o meera-bot .

# ── Runtime Stage ─────────────────────────────────────────────────────────────
FROM ubuntu:24.04

ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates \
    ffmpeg \
    nodejs \
    python3 \
    python3-pip \
    libopus0 \
    libstdc++6 \
    && rm -rf /var/lib/apt/lists/* \
    && pip3 install --break-system-packages yt-dlp

COPY dave/lib/libdave.so /usr/local/lib/libdave.so
RUN ldconfig

WORKDIR /app
COPY --from=builder /app/meera-bot .

RUN useradd -m -u 1001 meera && chown -R meera:meera /app
USER meera

ENTRYPOINT ["./meera-bot"]
CMD ["-config", "config.json"]
