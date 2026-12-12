FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY web ./web
RUN CGO_ENABLED=0 go test ./...
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/zpika-media .

FROM alpine:3.23

RUN addgroup -S -g 10001 media && \
    adduser -S -D -H -u 10001 -G media media && \
    apk add --no-cache ca-certificates tzdata
COPY --from=build /out/zpika-media /usr/local/bin/zpika-media
USER media
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/zpika-media"]
