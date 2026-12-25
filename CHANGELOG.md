# Changelog

What changes for people who run or use the bridge. Versions follow
[semantic versioning](https://semver.org/); before 1.0 a minor version may
change settings or behaviour, and says so here.

A release's notes are this file's section for its version, so write the section
before tagging (see [docs/RELEASING.md](docs/RELEASING.md)).

## [0.1.0]

The first release.

### What it does

- Bridges Mattermost channels and Matrix rooms in both directions: messages with
  formatting, edits, deletions, threads, reactions, files, mentions, membership,
  names, topics, pins and archiving. Teams become Matrix spaces.
- Shows Mattermost users in Matrix, and Matrix users in Mattermost, with their
  own names and avatars. People can link their two accounts and post as
  themselves on both sides.
- Optional: direct and group messages with each person's consent, typing,
  presence and read state, and end-to-end encrypted rooms.
- Announces calls on both sides with who is in them, and carries Mattermost call
  recordings to the room. With your own Element Call, `/matrix call` starts a
  call that both sides can join.
- Experimental: mirror mode, for moving a community from Mattermost to Matrix.
- A side panel in Mattermost, `/matrix doctor` to find setup problems, and
  Prometheus metrics.

[docs/CAPABILITIES.md](https://github.com/hanthor/mattermost-plugin-matrix-bridge/blob/master/docs/CAPABILITIES.md)
lists every feature, with its limits.

### Requirements

- Mattermost 10.7.1 or newer, any edition. No license is needed.
- A Matrix homeserver with application services. Tested on Synapse and
  Tuwunel (which does not pass on presence from Matrix).

### Which file to download

- `…-linux-amd64.tar.gz` for most servers, `…-linux-arm64.tar.gz` for ARM ones.
- The file without a platform in its name runs everywhere, and is much larger.

### Known limits

- The sound and picture of a Mattermost call are not relayed to Matrix, or the
  other way round.
- Someone who joins an Element Call from Mattermost without a Matrix account
  comes in as a guest, which works in public rooms and rooms that can be knocked
  on.
- In a cluster, some work is done per node; see
  [docs/OPERATIONS.md](https://github.com/hanthor/mattermost-plugin-matrix-bridge/blob/master/docs/OPERATIONS.md).
