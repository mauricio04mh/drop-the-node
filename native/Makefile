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

# Go code from proto/; needs protoc, protoc-gen-go and protoc-gen-go-grpc.
proto:
	protoc --go_out=. --go_opt=module=github.com/mauricio04mh/drop-the-node/native \
		--go-grpc_out=. --go-grpc_opt=module=github.com/mauricio04mh/drop-the-node/native \
		proto/dtn/v1/*.proto
