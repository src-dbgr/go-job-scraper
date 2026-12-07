# Makefile for job-scraper project

.PHONY: all clean build check test test-unit test-integration lint deps docker-up docker-down run cover sec-check k8s-manifests

# Default target
all: clean deps test build

# Clean up build artifacts and temporary files
clean:
	rm -f job-scraper
	rm -rf dist/
	go clean -testcache
	go clean

# Install/Update dependencies
deps:
	go mod download
	go mod tidy

# Run linter
lint:
	golangci-lint run

# Fast check without Docker or go.mod changes; same command as "check" in .agent-rules.json:
# gofmt, build, vet, unit tests with -race, golangci-lint
check:
	test -z "$$(gofmt -l $$(git ls-files "*.go"))" && go build ./... && go vet ./... && go test -race $$(go list ./... | grep -v /tests/integration) && golangci-lint run

# Build the application
build:
	mkdir -p dist
	go build -o dist/job-scraper ./cmd/scraper

# Run only unit tests
test-unit:
	go test -race ./...

# Run integration tests
test-integration:
	go test -v -tags=integration ./tests/integration

# Run all tests
test: test-unit test-integration

# Start Docker services
docker-up:
	docker compose up -d

# Stop Docker services
docker-down:
	docker compose down

# Run the application
run: build
	./dist/job-scraper

# Generate test coverage report
cover:
	mkdir -p coverage
	go test -coverprofile=coverage/coverage.out ./...
	go tool cover -html=coverage/coverage.out -o coverage/coverage.html

# Check for security vulnerabilities (needs a local govulncheck:
# go install golang.org/x/vuln/cmd/govulncheck@latest)
sec-check:
	govulncheck ./...
# Render the Kubernetes manifests (no cluster needed). The ConfigMaps are generated from
# configs/config.yaml and prompts/, which lie outside deployments/kubernetes, hence the
# disabled load restrictor. Deploy with: make -s k8s-manifests | kubectl apply -f -
k8s-manifests:
	@kubectl kustomize --load-restrictor LoadRestrictionsNone deployments/kubernetes
