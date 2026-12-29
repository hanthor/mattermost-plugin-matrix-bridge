# Changelog

What changes for people who run or use the bridge. Versions follow
[semantic versioning](https://semver.org/); before 1.0 a minor version may
change settings or behaviour, and says so here.

Adding a version here publishes its release: see [docs/RELEASING.md](docs/RELEASING.md).
Collect changes under `## [Unreleased]` until then.

## [Unreleased]

- Fixed: messages written in Mattermost while the Matrix server was down could
  reach Matrix in the wrong order once it was back. They now arrive in order,
  within seconds of its return instead of up to five minutes later.
- Fixed: a message written and deleted while the Matrix server was down could
  briefly appear in Matrix once it was back. It is no longer sent.
- A very large burst in one channel keeps its order, however long it is.

## [0.1.2]

- Fixed: when several hundred messages arrived in one channel or room at once,
  some reached the other side after newer ones. They now keep their order.
- Fixed: Matrix messages that were waiting when the plugin restarted could
  arrive in Mattermost in the wrong order.
- Fixed: a message that was being delivered while the bridge looked for
  undelivered ones could, rarely, be sent twice.
- Fixed: with encryption on, two encryption updates at the same moment could
  crash the plugin.
- Fixed: after someone moved from a password to the company login in Mattermost,
  the bridge could take a while to connect that login to their Matrix account.

## [0.1.1]

- Fixed: on a homeserver that uses Matrix Authentication Service, the bridge could
  not make its bot or, without mirror mode, the Matrix accounts of Mattermost
  users.
- Fixed: someone who joined a new channel while its Matrix room was still being
  created did not get into the room until they wrote something.
- Fixed: `/matrix map` in a channel that was just created could be undone by the
  room the bridge makes for new channels.
- Fixed: `/matrix call` right after everybody left a call in Matrix pointed to the
  old call and announced nothing. It now starts a new one.
- One company login for Mattermost and Matrix is now tested from start to finish.
  Mattermost 12.1 offers it without a license; the guide said otherwise.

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
