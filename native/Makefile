.PHONY: test race lint vectors proto

# Every package with its tests.
test:
	go test ./...

# The same, with the race detector.
race:
	go test -race ./...

lint:
	@unformatted="$$(gofmt -l .)"; if [ -n "$$unformatted" ]; then echo "$$unformatted"; exit 1; fi
	go vet ./...
	staticcheck ./...

# Reference vectors from the prototype (no Ray needed).
vectors:
	cd .. && python3 -I native/tools/gen_vectors.py prototype native/testdata/prototype_vectors.json

# Go code from proto/, with every tool pinned; nothing to install but Go.
proto:
	go run github.com/bufbuild/buf/cmd/buf@v1.76.0 lint
	go run github.com/bufbuild/buf/cmd/buf@v1.76.0 generate
