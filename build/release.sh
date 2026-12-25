#!/usr/bin/env bash
# Builds the files of a release into dist/release:
#
#   build/release.sh v0.1.0
#   build/release.sh --next    only prints the newest version in CHANGELOG.md
#
# - <plugin>-<version>.tar.gz              every platform
# - <plugin>-<version>-linux-amd64.tar.gz  one platform, about a fifth of the size
# - <plugin>-<version>-linux-arm64.tar.gz
# - SHA256SUMS
# - NOTES.md                               the version's section of CHANGELOG.md
#
# It neither tags nor publishes anything. See docs/RELEASING.md.
set -euo pipefail
cd "$(dirname "$0")/.."

tag=${1:?usage: build/release.sh vX.Y.Z, or --next}
if [ "$tag" = --next ]; then
	next=$(sed -n 's/^## \[\([0-9][^]]*\)\].*/\1/p' CHANGELOG.md | head -n 1)
	echo "v${next:?CHANGELOG.md has no version}"
	exit
fi
if ! [[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; then
	echo "\"$tag\" is not a version like v1.2.3 or v1.2.3-rc1" >&2
	exit 1
fi
version=${tag#v}

# From "## [0.1.0]" up to the next version.
notes=$(awk -v want="## [$version]" '
	index($0, "## [") == 1 { inside = index($0, want) == 1; next }
	inside { print }
' CHANGELOG.md)
if [ -z "${notes//[[:space:]]/}" ]; then
	echo "CHANGELOG.md has no section \"## [$version]\"" >&2
	exit 1
fi

# The version of a build comes from the tag on the commit, which does not exist
# until the release is published, so name it here. The binaries carry no debug symbols.
env -u MM_DEBUG -u MM_SERVICESETTINGS_ENABLEDEVELOPER \
	make dist BUILD_TAG_CURRENT="$tag" GO_BUILD_FLAGS="-ldflags '-s -w'"

id=$(build/bin/manifest id)
full="dist/$id-$version.tar.gz"
if [ ! -f "$full" ]; then
	echo "expected $full; plugin.json must not set a version of its own" >&2
	exit 1
fi

out=dist/release
mkdir -p "$out"
mv "$full" "$out/"

for platform in linux-amd64 linux-arm64; do
	work="dist/$platform"
	mkdir -p "$work"
	cp -r "dist/$id" "$work/"
	find "$work/$id/server/dist" -type f ! -name "plugin-$platform" -delete
	node -e '
		const fs = require("fs");
		const [file, platform] = process.argv.slice(1);
		const manifest = JSON.parse(fs.readFileSync(file, "utf8"));
		const executable = manifest.server.executables[platform];
		if (!executable) {
			throw new Error("plugin.json has no executable for " + platform);
		}
		manifest.server.executables = {[platform]: executable};
		fs.writeFileSync(file, JSON.stringify(manifest, null, 4) + "\n");
	' "$work/$id/plugin.json" "$platform"
	tar -C "$work" -czf "$out/$id-$version-$platform.tar.gz" "$id"
	rm -r "$work"
done

(cd "$out" && sha256sum ./*.tar.gz | sed 's# \./# #' >SHA256SUMS)
printf '%s\n' "$notes" | sed '/./,$!d' >"$out/NOTES.md"
ls -lh "$out"
