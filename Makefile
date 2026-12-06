NAME      := mcp-berlin-transport
REGISTRY  ?=
IMAGE_TAG ?= $(shell date +%Y%m%d)

.PHONY: test
test:
	gofmt -l . | (! grep .)
	go vet ./...
	go test -race ./...

.PHONY: build
build:
	CGO_ENABLED=0 go build -trimpath -o $(NAME) .

# make image REGISTRY=registry.example.lan [IMAGE_TAG=20260101-2]: linux/amd64, pushed.
.PHONY: image
image:
	@if [ -z "$(REGISTRY)" ]; then echo "REGISTRY is required, e.g. make image REGISTRY=registry.example.lan"; exit 1; fi
	docker buildx build --platform linux/amd64 --provenance=false --sbom=false \
	  --build-arg VERSION=$(IMAGE_TAG) \
	  -t $(REGISTRY)/$(NAME):latest \
	  -t $(REGISTRY)/$(NAME):$(IMAGE_TAG) \
	  --output type=registry .
