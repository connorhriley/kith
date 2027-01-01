.PHONY: build build-fleet test fmt fmt-check check vet menubar editor cross install clean

build:
	go build -ldflags="-s -w" -o bin/kith ./cmd/kith

build-fleet:
	go build -ldflags="-s -w" -o bin/kith-fleet ./cmd/kith-fleet

fmt:
	gofmt -w .

fmt-check:
	@unformatted="$$(gofmt -l .)"; if [ -n "$$unformatted" ]; then echo "Unformatted Go files:"; echo "$$unformatted"; exit 1; fi

vet:
	go vet ./...

test: vet
	go test -race ./...

check: fmt-check test editor
	node --check bin/kith-npm.mjs
	node --check plugins/kith/hooks/run.mjs
	bash -n install.sh
	node scripts/check-release-manifest.mjs
	git diff --check "$$(git hash-object -t tree /dev/null)"

menubar:
	node scripts/build-menubar.mjs
	node scripts/test-menubar.mjs

editor: build
	npm --prefix extensions/editor run check
	npm --prefix extensions/editor run package

cross:
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -ldflags="-s -w" -o artifacts/kith-darwin-arm64        ./cmd/kith
	CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go build -ldflags="-s -w" -o artifacts/kith-darwin-amd64        ./cmd/kith
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -ldflags="-s -w" -o artifacts/kith-linux-amd64         ./cmd/kith
	CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -ldflags="-s -w" -o artifacts/kith-linux-arm64         ./cmd/kith
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -ldflags="-s -w" -o artifacts/kith-fleet-darwin-arm64  ./cmd/kith-fleet
	CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go build -ldflags="-s -w" -o artifacts/kith-fleet-darwin-amd64  ./cmd/kith-fleet
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -ldflags="-s -w" -o artifacts/kith-fleet-linux-amd64   ./cmd/kith-fleet
	CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -ldflags="-s -w" -o artifacts/kith-fleet-linux-arm64   ./cmd/kith-fleet

install: build build-fleet menubar
	mkdir -p "$(HOME)/.local/share/kith/bin" "$(HOME)/.local/share/kith/modules"
	cp bin/kith "$(HOME)/.local/share/kith/bin/kith.new" && chmod 755 "$(HOME)/.local/share/kith/bin/kith.new" && mv -f "$(HOME)/.local/share/kith/bin/kith.new" "$(HOME)/.local/share/kith/bin/kith"
	cp bin/kith-fleet "$(HOME)/.local/share/kith/modules/kith-fleet.new" && chmod 755 "$(HOME)/.local/share/kith/modules/kith-fleet.new" && mv -f "$(HOME)/.local/share/kith/modules/kith-fleet.new" "$(HOME)/.local/share/kith/modules/kith-fleet"
	cp bin/kith-menubar "$(HOME)/.local/share/kith/bin/kith-menubar.new" && chmod 755 "$(HOME)/.local/share/kith/bin/kith-menubar.new" && mv -f "$(HOME)/.local/share/kith/bin/kith-menubar.new" "$(HOME)/.local/share/kith/bin/kith-menubar"
	"$(HOME)/.local/share/kith/bin/kith" install

clean:
	rm -rf bin/kith bin/kith-fleet bin/kith-menubar artifacts/ extensions/editor/dist/
