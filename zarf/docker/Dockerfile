# syntax=docker/dockerfile:1
# Compile the three Go commands and integration test runner, then copy them into one Alpine image.
FROM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY . .
ENV CGO_ENABLED=0
RUN --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -o /out/ ./cmd/... && \
    go test -c -o /out/check ./integration

FROM alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f
COPY --from=build /out/ /usr/local/bin/
USER 65532:65532
CMD ["logapi"]
