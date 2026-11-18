.PHONY: all web build test dev clean

all: build

web/node_modules: web/package.json
	cd web && npm ci

web: web/node_modules
	cd web && npm run build

build: web
	go build -o bin/cpmigrate ./cmd/cpmigrate

test:
	go vet ./...
	go test ./...
	cd web && npm run typecheck

# Backend with the config in this directory; run `cd web && npm run dev` next
# to it for the dashboard with hot reload (it proxies /api to :8080).
dev:
	go run ./cmd/cpmigrate -config config.json serve

clean:
	rm -rf bin web/dist/assets web/dist/index.html
