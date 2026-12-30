.PHONY: test race lint vectors proto e2e tune

# Every package with its tests.
test:
	go test ./...

# The same, with the race detector.
race:
	go test -race ./...

# Against real nodes: starts the cluster of deploy/cluster.sh if it is not up.
e2e:
	DTN_E2E=1 go test -count=1 -v -timeout 40m ./tests

# What the values of four parameters are based on (E5). About two hours.
tune:
	DTN_E2E=1 DTN_TUNE=1 go test -count=1 -v -timeout 180m -run TestTune ./tests

# Many clients, more requests than fit, and operations that contradict each
# other: one repetition, of about 17 minutes. It adds a line per case to
# tests/logs/load.jsonl.
.PHONY: load
load:
	mkdir -p tests/logs
	DTN_E2E=1 DTN_CONFLICT_ROUNDS=40 DTN_RESULTS=logs/load.jsonl go test -count=1 -v -timeout 60m \
		-run '^(TestLoad|TestOverload|TestUploadBurst|TestConflictingOperations|TestAFullStoreRefusesAtOnce)$$' ./tests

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

# Every pair of faults while clients play, upload and search. About 20 minutes.
.PHONY: pairs
pairs:
	DTN_E2E=1 DTN_PAIRS=1 go test -count=1 -v -timeout 60m -run TestEveryPairOfFaults ./tests
