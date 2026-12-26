.PHONY: build test vet menubar editor cross install clean

build:
	go build -ldflags="-s -w" -o bin/kith ./cmd/kith

test:
	go vet ./...
	go test -race ./...

menubar:
	node scripts/build-menubar.mjs
	node scripts/test-menubar.mjs

editor: build
	npm --prefix extensions/editor run check
	npm --prefix extensions/editor run package

cross:
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -ldflags="-s -w" -o artifacts/kith-darwin-arm64  ./cmd/kith
	CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go build -ldflags="-s -w" -o artifacts/kith-darwin-amd64  ./cmd/kith
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -ldflags="-s -w" -o artifacts/kith-linux-amd64   ./cmd/kith
	CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -ldflags="-s -w" -o artifacts/kith-linux-arm64   ./cmd/kith

install: build menubar
	mkdir -p "$(HOME)/.local/share/kith/bin"
	cp bin/kith "$(HOME)/.local/share/kith/bin/kith.new" && chmod 755 "$(HOME)/.local/share/kith/bin/kith.new" && mv -f "$(HOME)/.local/share/kith/bin/kith.new" "$(HOME)/.local/share/kith/bin/kith"
	cp bin/kith-menubar "$(HOME)/.local/share/kith/bin/kith-menubar.new" && chmod 755 "$(HOME)/.local/share/kith/bin/kith-menubar.new" && mv -f "$(HOME)/.local/share/kith/bin/kith-menubar.new" "$(HOME)/.local/share/kith/bin/kith-menubar"
	"$(HOME)/.local/share/kith/bin/kith" install
