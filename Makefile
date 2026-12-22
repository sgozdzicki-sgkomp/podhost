DOCKER  ?= docker
IMAGE   ?= podhost-builder
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.0.0-dev)
ARCHES  ?= amd64 arm64
FORMATS ?= deb rpm

# Kontener działa jako Twój UID/GID, więc pliki w dist/ nie są własnością roota.
# Cache Go leży w .cache/ (w repo, ignorowany przez git).
RUN = $(DOCKER) run --rm \
	--user $(shell id -u):$(shell id -g) \
	-e HOME=/tmp \
	-e GOCACHE=/src/.cache/go-build -e GOMODCACHE=/src/.cache/go-mod \
	-e VERSION="$(VERSION)" -e ARCHES="$(ARCHES)" -e FORMATS="$(FORMATS)" \
	-v "$(CURDIR)":/src -w /src $(IMAGE)

.PHONY: builder packages deb rpm lint test gotest shell clean

builder:            ## zbuduj obraz buildera
	$(DOCKER) build -f build/Dockerfile -t $(IMAGE) build/

packages: builder   ## zbuduj deb + rpm (ARCHES, FORMATS, VERSION nadpisywalne)
	@mkdir -p .cache
	$(RUN) bash scripts/build-packages.sh

deb:                ## tylko deb
	$(MAKE) packages FORMATS=deb

rpm:                ## tylko rpm
	$(MAKE) packages FORMATS=rpm

gotest: builder     ## testy jednostkowe Go w kontenerze
	@mkdir -p .cache
	$(RUN) sh -c 'go vet ./... && go test -count=1 ./...'

lint: builder       ## lintian + listing zawartości
	$(RUN) bash scripts/lint-packages.sh

test:               ## instalacja/usunięcie w czystych kontenerach Debian/Ubuntu/Rocky/Alma
	DOCKER=$(DOCKER) bash scripts/test-install.sh

shell: builder      ## powłoka w kontenerze buildera
	$(DOCKER) run --rm -it --user $(shell id -u):$(shell id -g) -e HOME=/tmp \
		-v "$(CURDIR)":/src -w /src $(IMAGE) bash

clean:
	rm -rf dist .cache
