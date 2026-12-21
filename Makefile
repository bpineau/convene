.PHONY: all build install fmt vet lint vulncheck test check clean

all: check build

build:
	go build -o convene .

install:
	go install .

fmt:
	@unformatted=$$(gofmt -l .); \
	if [ -n "$$unformatted" ]; then \
		echo "Unformatted Go files:"; \
		echo "$$unformatted"; \
		exit 1; \
	fi

vet:
	go vet ./...

lint:
	golangci-lint run ./...

vulncheck:
	govulncheck ./...

test:
	go test -race -timeout 120s -count=1 ./...

check: fmt vet lint vulncheck test

clean:
	rm -f convene
