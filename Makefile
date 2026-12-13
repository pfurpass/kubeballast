BINARY  := kubeballast
PKG     := ./cmd/kubeballast
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
IMAGE   ?= ghcr.io/pfurpass/kubeballast:dev

.PHONY: build run-mock test vet fmt clean site docker-build kind-up kind-demo kind-deploy kind-down

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o bin/$(BINARY) $(PKG)

run-mock:
	go run $(PKG) --mock

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -s -w .

clean:
	rm -rf bin/ _site/

# Project website for GitHub Pages: assembled into _site/ from site/, the
# README screenshots and the dashboard's embedded fonts.
site:
	rm -rf _site && mkdir -p _site/fonts
	cp -R site/. _site/
	cp docs/*.png internal/web/static/favicon.svg _site/
	cp internal/web/static/vendor/fonts/* _site/fonts/

docker-build:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE) .

# Local playground (kind + metrics-server + mis-sized demo workloads)
kind-up:
	hack/kind-setup.sh up

kind-demo:
	hack/kind-setup.sh demo

kind-deploy:
	IMAGE=$(IMAGE) hack/kind-setup.sh deploy

kind-down:
	hack/kind-setup.sh down
