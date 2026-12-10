VERSION ?= 0.3.0
IMAGE   ?= ghcr.io/scheff-of-staff/scheff-coder
SANDBOX_IMAGE ?= ghcr.io/scheff-of-staff/scheff-coder-sandbox
EGRESS_IMAGE ?= ghcr.io/scheff-of-staff/scheff-coder-egress

.PHONY: build test vet check image image-service image-sandbox image-egress release release-service release-sandbox release-egress ship clean pii-scan

BUILDFLAGS = -trimpath -ldflags="-X main.version=$(VERSION)"
build:
	go build $(BUILDFLAGS) -o bin/scheff-coder ./cmd/scheff-coder
	go build $(BUILDFLAGS) -o bin/scheff-coder-sandbox ./cmd/scheff-coder-sandbox
	go build $(BUILDFLAGS) -o bin/scheff-coder-egress ./cmd/scheff-coder-egress

test:
	go test ./...

vet:
	go vet ./...

check: vet test

# Build both architectures (amd64 servers, arm64 laptops) with buildx and push in one step (a multi-arch image
# can't be --load'ed locally). Needs `docker login ghcr.io` first.
# ghcr reads the repo link and description of a multi-arch image from
# its index, so they go there as annotations as well as image labels.
# All three images link to this repository.
SOURCE_URL ?= $(subst ghcr.io/,https://github.com/,$(IMAGE))
# `make release` pushes; the release workflow's dry run sets it empty.
RELEASE_OUTPUT ?= --push
PLATFORMS ?= linux/amd64,linux/arm64
release: release-service release-sandbox release-egress
release-service:
	docker buildx build --platform $(PLATFORMS) --build-arg VERSION=$(VERSION) \
		--annotation "index:org.opencontainers.image.source=$(SOURCE_URL)" \
		--annotation "index:org.opencontainers.image.description=Coding agent for Scheff of Staff" \
		--annotation "index:org.opencontainers.image.licenses=Apache-2.0" \
		-t $(IMAGE):$(VERSION) -t $(IMAGE):latest $(RELEASE_OUTPUT) .
release-sandbox:
	docker buildx build --platform $(PLATFORMS) --build-arg VERSION=$(VERSION) -f Dockerfile.sandbox \
		--annotation "index:org.opencontainers.image.source=$(SOURCE_URL)" \
		--annotation "index:org.opencontainers.image.description=Coding agent for Scheff of Staff: the sandbox" \
		--annotation "index:org.opencontainers.image.licenses=Apache-2.0" \
		-t $(SANDBOX_IMAGE):$(VERSION) -t $(SANDBOX_IMAGE):latest $(RELEASE_OUTPUT) .
release-egress:
	docker buildx build --platform $(PLATFORMS) --build-arg VERSION=$(VERSION) -f Dockerfile.egress \
		--annotation "index:org.opencontainers.image.source=$(SOURCE_URL)" \
		--annotation "index:org.opencontainers.image.description=Coding agent for Scheff of Staff: the egress proxy" \
		--annotation "index:org.opencontainers.image.licenses=Apache-2.0" \
		-t $(EGRESS_IMAGE):$(VERSION) -t $(EGRESS_IMAGE):latest $(RELEASE_OUTPUT) .

# Registry-free deploy: build the three images for the server's platform and
# stream them over SSH into the server's Docker. No registry, no tokens.
# HOST is the server's SSH name: pass it (`make ship HOST=myserver`) or
# set it once in the gitignored local.mk (`HOST = myserver`).
PLATFORM ?= linux/amd64
-include local.mk
ship:
	@test -n "$(HOST)" || { echo "set HOST: make ship HOST=<server>, or HOST = <server> in local.mk"; exit 2; }
	docker buildx build --platform $(PLATFORM) --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) --load .
	docker buildx build --platform $(PLATFORM) --build-arg VERSION=$(VERSION) -f Dockerfile.sandbox -t $(SANDBOX_IMAGE):$(VERSION) --load .
	docker buildx build --platform $(PLATFORM) --build-arg VERSION=$(VERSION) -f Dockerfile.egress -t $(EGRESS_IMAGE):$(VERSION) --load .
	docker save $(IMAGE):$(VERSION) $(SANDBOX_IMAGE):$(VERSION) $(EGRESS_IMAGE):$(VERSION) | gzip | ssh $(HOST) 'gunzip | docker load'

# Local single-arch images for testing on this machine.
image: image-service image-sandbox image-egress
image-service:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) .
image-sandbox:
	docker build --build-arg VERSION=$(VERSION) -f Dockerfile.sandbox -t $(SANDBOX_IMAGE):$(VERSION) .
image-egress:
	docker build --build-arg VERSION=$(VERSION) -f Dockerfile.egress -t $(EGRESS_IMAGE):$(VERSION) .

clean:
	rm -rf bin

# Personal-data scan (patterns in the gitignored .pii-patterns, or
# $PII_PATTERNS in CI). Prints file and line numbers, never the match.
pii-scan:
	python3 scripts/pii_scan.py --summary
