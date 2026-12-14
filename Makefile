GO ?= go
PACKAGE := ./cmd/drt
VERSION_FILE := cmd/drt/VERSION
WINDOWS_RESOURCE := cmd/drt/rsrc_windows_amd64.syso

.PHONY: install windows windows-amd64 print-version resources bump

install:
	$(GO) install -ldflags='-s -w' $(PACKAGE)

windows: windows-amd64

windows-amd64:
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags='-s -w' -o dist/windows-amd64/drt.exe $(PACKAGE)

validate_version = LC_ALL=C awk -F. '{ sub(/\r$$/, ""); if (NR != 1 || $$0 !~ /^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$$/ || $$1 > 65535 || $$2 > 65535 || $$3 > 65535) bad = 1 } END { if (NR != 1 || bad) exit 1; print }'
require_version = version=$$($(validate_version) $(VERSION_FILE)) || { echo 'Invalid $(VERSION_FILE): expected X.Y.Z (components 0 through 65535, no leading zeros).' >&2; exit 1; }
generate_resources = (host_os=$$($(GO) env GOHOSTOS) && host_arch=$$($(GO) env GOHOSTARCH) && \
	cd $(PACKAGE) && GOOS=$$host_os GOARCH=$$host_arch $(GO) run github.com/tc-hib/go-winres@v0.3.3 make --arch amd64 --file-version "$$version" --product-version "$$version")

print-version:
	@$(require_version); printf '%s\n' "$$version"

resources:
	@$(require_version); $(generate_resources)

bump: export DRT_BUMP_VERSION := $(value VERSION)
bump:
	@set -eu; \
	$(require_version); \
	if [ -z "$$DRT_BUMP_VERSION" ]; then \
		new_version=$$(printf '%s\n' "$$version" | LC_ALL=C awk -F. '$$3 < 65535 {printf "%d.%d.%d\n", $$1, $$2, $$3+1; ok=1} END {if (!ok) exit 1}') || { \
			echo 'Patch version is already 65535. Specify the next version with VERSION=X.Y.Z.' >&2; exit 1; \
		}; \
	else \
		new_version=$$(printf '%s\n' "$$DRT_BUMP_VERSION" | $(validate_version)) || { \
			echo 'Invalid VERSION: expected X.Y.Z (components 0 through 65535, no leading zeros).' >&2; exit 1; \
		}; \
	fi; \
	printf '%s\n' "$$version" "$$new_version" | LC_ALL=C awk -F. 'NR == 1 {major=$$1+0; minor=$$2+0; patch=$$3+0; next} {exit !($$1 > major || ($$1 == major && ($$2 > minor || ($$2 == minor && $$3 > patch))))}' || { \
		echo "New version $$new_version must be greater than $$version." >&2; exit 1; \
	}; \
	git symbolic-ref --quiet HEAD >/dev/null || { echo 'Switch to a branch before bumping the version.' >&2; exit 1; }; \
	status=$$(git status --porcelain --untracked-files=normal); \
	if [ -n "$$status" ]; then echo 'Commit or remove existing worktree changes before bumping the version.' >&2; exit 1; fi; \
	git ls-files --error-unmatch -- $(VERSION_FILE) $(WINDOWS_RESOURCE) >/dev/null; \
	version=$$new_version; tag=v$$version-lw; ref=refs/tags/$$tag; \
	if git show-ref --verify --quiet "$$ref"; then echo "Local tag $$tag already exists." >&2; exit 1; fi; \
	remote_tags=$$(git ls-remote --refs origin "$$ref"); \
	if [ -n "$$remote_tags" ]; then echo "Tag $$tag already exists on origin." >&2; exit 1; fi; \
	printf '%s\n' "$$version" > $(VERSION_FILE); \
	$(generate_resources); \
	git commit -m "chore(release): bump version to $$version" -- $(VERSION_FILE) $(WINDOWS_RESOURCE); \
	git tag --no-sign "$$tag" HEAD; \
	if ! git -c push.followTags=false push origin "$$ref:$$ref"; then \
		echo "Commit and local tag $$tag were kept. To retry: git push origin $$ref:$$ref" >&2; exit 1; \
	fi; \
	echo "Pushed $$tag. Run Build and Release for this tag with release and all platforms selected."
