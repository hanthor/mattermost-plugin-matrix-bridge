# Making a release

Pushing a tag such as `v0.1.0` builds the release and leaves it as a **draft** on
the [releases page](https://github.com/hanthor/mattermost-plugin-matrix-bridge/releases).
Nothing is public until somebody publishes the draft.

1. **Write the changelog.** Add a `## [x.y.z]` section to
   [CHANGELOG.md](../CHANGELOG.md); it becomes the release notes. Merge it.
2. **Check that `master` is green**, the end-to-end suite included. The release
   workflow only builds, it does not test.
3. **Tag the commit:**

   ```bash
   git checkout master
   ```

   ```bash
   git pull
   ```

   ```bash
   git tag -a v0.1.0 -m "v0.1.0"
   ```

   ```bash
   git push origin v0.1.0
   ```

4. **Read the draft and publish it.** Install the Linux file on a test server
   first if you can.

A tag with a suffix, such as `v0.2.0-rc1`, makes a pre-release from the section of
the version it leads up to.

## Trying it without a tag

`build/release.sh v0.1.0` makes the same files in `dist/release`. Pull requests
that touch the build do that too, as does running the **release** workflow by hand;
the files are attached to the workflow run.

## What is in a release

| File | For |
|---|---|
| `…-x.y.z-linux-amd64.tar.gz` | Most servers |
| `…-x.y.z-linux-arm64.tar.gz` | ARM servers |
| `…-x.y.z.tar.gz` | Every platform the plugin builds for, macOS and Windows included |
| `SHA256SUMS` | Checking a download |

The version comes from the tag; do not set one in `plugin.json`. The bundles are
not signed, so installing them needs an upload by an administrator, not the
Marketplace.
