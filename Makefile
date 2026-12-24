testpkg:
	./tests/test.sh ./pkg/...

test:
	./tests/test.sh

lint:
	golangci-lint run

dev:
	mkdir -p ./data/tmp
	air -c ./.air.toml start .
