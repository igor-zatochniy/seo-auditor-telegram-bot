# syntax=docker/dockerfile:1
FROM golang:1.26.12-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
COPY migrations ./migrations
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /seobot ./cmd/seobot

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=builder --chown=nonroot:nonroot /seobot /seobot
COPY internal/cards/fonts/LICENSE.txt /licenses/IBM-Plex-OFL.txt
USER nonroot:nonroot

HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 CMD ["/seobot", "healthcheck"]
ENTRYPOINT ["/seobot"]
