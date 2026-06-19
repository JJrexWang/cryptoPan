# cryptoPan Makefile — Docker build + test shortcuts
#
# Usage:
#   make build        single-arch build (fastest, ~1-2 min)
#   make buildx       multi-arch build (amd64+arm64, ~5-10 min)
#   make test         build + end-to-end test (single-arch)
#   make testx        buildx multi-arch + test
#   make push         build + push latest to GHCR
#   make push TAG=v0.6.2
#   make pushx        multi-arch build + push to GHCR
#   make clean        remove local images
#   make help         show this help

.DEFAULT_GOAL := help

# ---- Docker build/test targets ----

build:
	@./scripts/build.sh --tag latest

buildx:
	@./scripts/build.sh --multi --tag latest

test:
	@./scripts/build.sh --test

testx:
	@./scripts/build.sh --multi --test

push TAG?=latest:
	@./scripts/build.sh --push --tag $(TAG)

pushx:
	@./scripts/build.sh --all --tag latest

# ---- Container management ----

clean:
	@sudo docker rmi cryptopan:latest cryptopan:test 2>/dev/null || true
	@echo "cleaned local images"

stop:
	@sudo docker stop cpm-test 2>/dev/null && echo "cpm-test stopped" || echo "cpm-test not running"
	@sudo docker compose -f /tmp/cryptopan-test-*/docker-compose.yml down 2>/dev/null || true

shell:
	@sudo docker exec -it cpm-test sh

logs:
	@sudo docker logs -f cpm-test

full-clean:
	@sudo docker images | grep -E "^cryptopan|^ghcr.io/jjrexwang/cryptopan" | awk '{print $$3}' | xargs -r sudo docker rmi -f 2>/dev/null
	@echo "done"

image-info:
	@sudo docker images cryptopan ghcr.io/jjrexwang/cryptopan --format "table {{.Repository}}:{{.Tag}}	{{.ID}}	{{.Size}}"

# ---- Go dev targets ----

go-build:
	@cd /home/jjrex/.openclaw/workspace/cryptoPan && \
	 /home/jjrex/go/bin/go build -o cryptopan ./cmd/cryptopan && \
	 echo "built: ./cryptopan"

go-test:
	@cd /home/jjrex/.openclaw/workspace/cryptoPan && \
	 /home/jjrex/go/bin/go test -count=1 ./...

# ---- Help ----

help:
	@echo "cryptoPan Makefile — Docker build + test"
	@echo ""
	@echo "Docker build (local iteration):"
	@echo "  make build        single-arch build (fastest)"
	@echo "  make buildx       multi-arch build (amd64+arm64)"
	@echo "  make test         build + end-to-end test"
	@echo "  make testx        buildx multi-arch + test"
	@echo ""
	@echo "GHCR push:"
	@echo "  make push         build + push latest to GHCR"
	@echo "  make push TAG=v0.6.2   push a specific version"
	@echo "  make pushx        multi-arch + push to GHCR"
	@echo ""
	@echo "Container:"
	@echo "  make shell        docker exec -it cpm-test sh"
	@echo "  make logs         docker logs -f cpm-test"
	@echo "  make stop         stop cpm-test container"
	@echo "  make clean        remove local images"
	@echo ""
	@echo "Go dev:"
	@echo "  make go-build     compile Go binary (no docker)"
	@echo "  make go-test      Go unit tests"
	@echo "  make image-info   show local image info"
