export CGO_ENABLED := 0
export GOWORK := off

.PHONY: build check generate package
build:
	mkdir -p bin
	go build -trimpath -o bin/ ./cmd/porcupine

check:
	go run ./internal/cmd/gencli -check
	go vet ./...
	go test ./...
	@test -z "$$(gofmt -l cmd internal)" || (gofmt -l cmd internal && exit 1)

generate:
	go run ./internal/cmd/gencli

package:
	go run ./internal/cmd/package-cli dist
