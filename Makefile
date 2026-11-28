BIN      := gomon
VERSION  ?= dev
GOFLAGS  := -buildvcs=false
LDFLAGS  := -s -w -X main.version=$(VERSION)

.PHONY: all build test vet run build-all clean

all: build

build:
	CGO_ENABLED=0 go build $(GOFLAGS) -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/gomon

test:
	go test $(GOFLAGS) ./...

vet:
	go vet $(GOFLAGS) ./...

run: build
	./$(BIN) --once

# 交叉编译：覆盖常见云服务器与树莓派架构，全部为静态二进制
build-all:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build $(GOFLAGS) -trimpath -ldflags "$(LDFLAGS)" -o dist/gomon-linux-amd64 ./cmd/gomon
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build $(GOFLAGS) -trimpath -ldflags "$(LDFLAGS)" -o dist/gomon-linux-arm64 ./cmd/gomon
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build $(GOFLAGS) -trimpath -ldflags "$(LDFLAGS)" -o dist/gomon-linux-armv7 ./cmd/gomon

clean:
	rm -rf $(BIN) dist
