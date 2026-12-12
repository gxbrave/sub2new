FROM golang:1.24-alpine AS build

WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o /out/sub2new ./cmd/sub2new

FROM alpine:3.22
RUN addgroup -S sub2new && adduser -S -G sub2new sub2new
COPY --from=build /out/sub2new /usr/local/bin/sub2new
USER sub2new
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/sub2new"]
