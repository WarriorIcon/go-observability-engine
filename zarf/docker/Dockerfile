# syntax=docker/dockerfile:1
# Build a standalone workload or the full demo (the default target) from this checkout.
FROM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY . .
ENV CGO_ENABLED=0
RUN --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -o /out/shortener ./cmd/shortener

FROM build AS tools
RUN --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -o /out/ ./cmd/logapi ./cmd/traffic ./cmd/edge && \
    go test -c -o /out/check ./integration

FROM alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f AS runtime
USER 65532:65532

FROM runtime AS standalone
COPY --from=build /out/shortener /usr/local/bin/shortener
EXPOSE 8080
ENTRYPOINT ["shortener", "-standalone"]

FROM runtime AS demo
COPY --from=tools /out/ /usr/local/bin/
CMD ["logapi"]
