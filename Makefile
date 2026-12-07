BIN      := gomon
VERSION  ?= dev
GOFLAGS  := -buildvcs=false
LDFLAGS  := -s -w -X main.version=$(VERSION)
PREFIX   ?= /opt/gomon
UNIT     ?= gomon.service

.PHONY: all build test vet run build-all clean deploy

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

# 本机快速更新：编译后原子替换已安装的二进制并重启服务
deploy: build
	@echo ">> 安装到 $(PREFIX)/$(BIN)"
	@sudo install -m 0755 $(BIN) $(PREFIX)/$(BIN).new
	@sudo mv $(PREFIX)/$(BIN).new $(PREFIX)/$(BIN)
	@echo ">> 重启 $(UNIT)"
	@if systemctl list-unit-files 2>/dev/null | grep -q '^$(UNIT)'; then \
		sudo systemctl restart $(UNIT); \
		sleep 1; \
		sudo systemctl --no-pager --lines=5 status $(UNIT) || true; \
	else \
		echo "未找到 systemd 单元 $(UNIT)，请先执行 sudo bash install.sh"; \
	fi
