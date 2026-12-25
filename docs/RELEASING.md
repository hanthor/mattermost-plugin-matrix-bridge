# Making a release

GitHub builds releases by itself. There is nothing to run.

1. **Add the version to [CHANGELOG.md](../CHANGELOG.md)**, as a `## [x.y.z]` section
   above the older ones, and merge it into `master`. The section becomes the release
   notes. A version such as `0.2.0-rc1` becomes a pre-release.
2. **That is all.** When the tests on `master` pass, the release appears on the
   [releases page](https://github.com/hanthor/mattermost-plugin-matrix-bridge/releases)
   with its files, notes and tag. There is no further step to approve it, so review
   the changelog in the pull request.

If no release appears, look at the
[release workflow](https://github.com/hanthor/mattermost-plugin-matrix-bridge/actions/workflows/release.yml):
it says when a version is released already or which tests did not pass. Its **Run
workflow** button tries again.

Pull requests that touch the build make the same files without releasing them; they are
attached to the workflow run. `build/release.sh v0.1.0` makes them on your machine.

## What is in a release

| File | For |
|---|---|
| `…-x.y.z-linux-amd64.tar.gz` | Most servers |
| `…-x.y.z-linux-arm64.tar.gz` | ARM servers |
| `…-x.y.z.tar.gz` | Every platform the plugin builds for, macOS and Windows included |
| `SHA256SUMS` | Checking a download |

The version comes from the changelog; do not set one in `plugin.json`. The bundles are
not signed, so installing them needs an upload by an administrator, not the
Marketplace.
