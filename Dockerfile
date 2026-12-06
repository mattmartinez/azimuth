# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS build
ARG TARGETOS=linux
ARG TARGETARCH
ARG VERSION=dev

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN mkdir -p /out/state \
    && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
       go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/azimuth ./cmd/azimuth

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/azimuth /usr/local/bin/azimuth
COPY --from=build --chown=65532:65532 /out/state /state

ENV AZIMUTH_STATE=/state/azimuth-state.json

EXPOSE 8045
ENTRYPOINT ["/usr/local/bin/azimuth"]
CMD ["serve", "/config", "--bind", "0.0.0.0", "--port", "8045", "--state", "/state/azimuth-state.json"]
