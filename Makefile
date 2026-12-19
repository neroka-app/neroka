VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse HEAD 2>/dev/null || echo none)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
IMAGE   ?= neroka/neroka
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)

.PHONY: build test lint docker run integration assets
build:
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/ ./cmd/...

test:
	go test ./...

lint:
	golangci-lint run

docker:
	docker build --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) \
		--build-arg DATE=$(DATE) -t $(IMAGE):local .

run: build
	bin/neroka

# Needs a running instance, a webhook URL and the channel it serves.
integration:
	go test -tags=integration -v -count=1 ./integration/...

# Imports the assets of the image tools (prompt fragments, modifier files,
# identity references) from the three prior-art checkouts into the asset
# directory, then pins their hashes. The assets are private data: they stay
# out of the repository and out of the binary.
#   make assets SRC=<directory holding photobooth-rs, loupe-rs and mimic>
# The destination is NEROKA_ASSETS_DIR, or <NEROKA_DATA_DIR>/assets.
ASSETS_DIR ?= $(if $(NEROKA_ASSETS_DIR),$(NEROKA_ASSETS_DIR),$(if $(NEROKA_DATA_DIR),$(NEROKA_DATA_DIR),./data)/assets)
assets:
	$(if $(SRC),,$(error SRC is required: the directory that holds photobooth-rs, loupe-rs and mimic))
	@for tool in photobooth-rs loupe-rs mimic; do test -d "$(SRC)/$$tool/assets" || { echo "$(SRC)/$$tool/assets is missing"; exit 1; }; done
	mkdir -p $(ASSETS_DIR)/refs $(ASSETS_DIR)/photobooth $(ASSETS_DIR)/loupe $(ASSETS_DIR)/mimic
	cp -R $(SRC)/photobooth-rs/assets/refs/. $(ASSETS_DIR)/refs/
	cp -R $(SRC)/photobooth-rs/assets/modifiers $(ASSETS_DIR)/photobooth/
	cp -R $(SRC)/photobooth-rs/assets/prompts $(ASSETS_DIR)/photobooth/
	cp -R $(SRC)/loupe-rs/assets/prompts $(ASSETS_DIR)/loupe/
	cp -R $(SRC)/mimic/assets/prompts $(ASSETS_DIR)/mimic/
	chmod -R go-rwx $(ASSETS_DIR)
	find $(ASSETS_DIR) -type d -exec chmod 700 {} +
	NEROKA_ASSETS_DIR=$(ASSETS_DIR) go run ./cmd/nerokatools refs lock
