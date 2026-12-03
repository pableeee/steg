## help: show makefile usage
MOCKGENERATE := go run github.com/golang/mock/mockgen@v1.7.0-rc.1

.PHONY: mocks
mocks:
	$(MOCKGENERATE) -source=cipher/cipher.go -destination=mocks/cipher/cipher.go
	$(MOCKGENERATE) -source=cursors/cursor.go -destination=mocks/cursors/cursor.go

.PHONY: test
test:
	@go test ./...

## vet: run go vet over hand-written packages
# mocks/ is excluded: gomock's generated recorder methods are named after the
# interface methods they record but return *gomock.Call, which trips vet's
# stdmethods check for any interface method sharing a name with a stdlib one
# (ReadByte, WriteByte). Nothing in the generated code is fixable from here.
.PHONY: vet
vet:
	@go vet $$(go list ./... | grep -v '/mocks/')

build:
	cd cmd/steg && go build

## install: install the steg binary to $(GOPATH)/bin (or $GOBIN if set)
.PHONY: install
install:
	go install ./cmd/steg

## web: build the browser app (steg.wasm + web/) into dist/web
# Serve dist/web over HTTP to use it: `python3 -m http.server -d dist/web`.
.PHONY: web
web:
	mkdir -p dist/web
	GOOS=js GOARCH=wasm go build -trimpath -ldflags="-s -w" -o dist/web/steg.wasm ./cmd/stegwasm
	cp "$$(go env GOROOT)/lib/wasm/wasm_exec.js" dist/web/
	cp web/* dist/web/

## extension: build the Chrome extension into dist/extension and dist/steg-extension.zip
# Load dist/extension with chrome://extensions → Developer mode → Load unpacked.
# The page's CSP is widened so it can download images from the sites the user
# grants (the manifest's optional host permissions); the web build keeps
# connect-src to itself and api.github.com.
.PHONY: extension
extension: web
	mkdir -p dist/extension
	cp dist/web/* extension/* dist/extension/
	sed -i "s|connect-src 'self' https://api.github.com|connect-src 'self' https: http: data:|" dist/extension/index.html
	grep -q "connect-src 'self' https: http: data:" dist/extension/index.html
	cd dist/extension && python3 -m zipfile -c ../steg-extension.zip *
## web-test: browser tests of the web app and the extension (see cmd/stegwasm/e2e/run.sh)
.PHONY: web-test
web-test: extension
	cmd/stegwasm/e2e/run.sh
