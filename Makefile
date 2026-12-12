APP := sub2new

.PHONY: test vet build linux-amd64 docker

test:
	go test ./...

vet:
	go vet ./...

build:
	go build -trimpath -o bin/$(APP) ./cmd/sub2new

linux-amd64:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o bin/$(APP)-linux-amd64 ./cmd/sub2new

docker:
	docker build --platform linux/amd64 -t sub2new:local .
