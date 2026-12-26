# SPDX-License-Identifier: GPL-3.0-only
.PHONY: build test verify cross package launchers

build: launchers
	CGO_ENABLED=0 go build -trimpath -o build/domino ./cmd/domino

launchers:
	@sh scripts/build-launchers.sh

test: launchers
	go test -count=1 ./...

verify: build
	go vet ./...
	DOMINO_NO_UPDATE_CHECK=1 DOMINO_TEST_CLI="$(CURDIR)/build/domino" go test -race -count=1 ./...

cross: launchers
	@set -e; for system in darwin linux; do \
		for arch in arm64 amd64; do \
			echo "Building $$system/$$arch"; \
			CGO_ENABLED=0 GOOS=$$system GOARCH=$$arch go build -trimpath -o build/domino-$$system-$$arch ./cmd/domino; \
		done; \
	done

package: cross
	@mkdir -p build/packages
	@set -eu; for binary in build/domino-darwin-arm64 build/domino-darwin-amd64 build/domino-linux-arm64 build/domino-linux-amd64; do \
		name=$${binary##*/}; \
		dir=$$(mktemp -d); \
		trap 'rm -rf "$$dir"' EXIT; \
		cp "$$binary" "$$dir/domino"; \
		mkdir "$$dir/domino-targets"; \
		for other in build/domino-darwin-arm64 build/domino-darwin-amd64 build/domino-linux-arm64 build/domino-linux-amd64; do \
			if [ "$$other" != "$$binary" ]; then cp "$$other" "$$dir/domino-targets/"; fi; \
		done; \
		(cd build && shasum -a 256 domino-darwin-arm64 domino-darwin-amd64 domino-linux-arm64 domino-linux-amd64) > "$$dir/domino-targets/SHA256SUMS"; \
		ln -s domino "$$dir/domino-install"; \
		cp -R licenses "$$dir/"; \
		cp LICENSE NOTICE install.sh "$$dir/"; \
		COPYFILE_DISABLE=1 tar --format=ustar -czf "build/packages/$$name.tar.gz" -C "$$dir" domino domino-install domino-targets install.sh LICENSE NOTICE licenses; \
		rm -rf "$$dir"; \
		trap - EXIT; \
	done
	cd build/packages && shasum -a 256 domino-*.tar.gz > SHA256SUMS
	DOMINO_NO_UPDATE_CHECK=1 DOMINO_PACKAGES="$(CURDIR)/build/packages" go test -count=1 -tags packagecheck -run '^TestPlatformPackages$$' ./cmd/domino
