# Mattermost bridge for Matrix

[![CI](https://github.com/hanthor/mattermost-plugin-matrix-bridge/actions/workflows/ci.yml/badge.svg)](https://github.com/hanthor/mattermost-plugin-matrix-bridge/actions/workflows/ci.yml)
[![End-to-end](https://github.com/hanthor/mattermost-plugin-matrix-bridge/actions/workflows/e2e.yml/badge.svg)](https://github.com/hanthor/mattermost-plugin-matrix-bridge/actions/workflows/e2e.yml)

A Mattermost plugin that bridges Mattermost channels and Matrix rooms in both
directions. It runs inside your Mattermost server and talks to your Matrix
homeserver as a Matrix [Application Service](https://spec.matrix.org/latest/application-service-api/),
so Mattermost users appear in Matrix as real-looking puppet ("ghost") users and
Matrix users appear in Mattermost as remote users with their names and avatars.

## See it in action

The same conversation in Mattermost and in Element, with messages, threads,
reactions, calls and avatars flowing both ways, and mirror mode for moving
to Matrix. These screenshots are regenerated
from the current code by the [walkthrough](docs/WALKTHROUGH.md), which also
covers setup on both sides step by step.

| Mattermost | Element |
| --- | --- |
| ![Reactions from both networks on one post, in Mattermost](docs/walkthrough/feature-mm-reactions.png) | ![The same post and reactions in Element](docs/walkthrough/feature-element-reactions.png) |
| ![Alice's Matrix message in Mattermost](docs/walkthrough/feature-mm-message-from-matrix.png) | ![Carol's Mattermost message sent from her own Matrix account](docs/walkthrough/feature-element-double-puppet.png) |
| ![A call started from Matrix, shown as a card in Mattermost](docs/walkthrough/feature-mm-call-card.png) | ![A Mattermost call announced in Element](docs/walkthrough/feature-element-call-notice.png) |
| ![The Matrix bridge panel in Mattermost](docs/walkthrough/feature-mm-panel.png) | ![Claiming a Matrix account from the panel](docs/walkthrough/mirror/mirror-mm-panel-claimed.png) |
| ![Mirror mode: Carol claims her Matrix account](docs/walkthrough/mirror/mirror-mm-claim.png) | ![Mirror mode: mirrored people are real Matrix accounts](docs/walkthrough/mirror/mirror-element-members.png) |

Setting it up takes a plugin upload, one settings page and one file on the
homeserver; the full tour, from install to identity linking, is in
[docs/WALKTHROUGH.md](docs/WALKTHROUGH.md).

## What is bridged

| Feature | Mattermost → Matrix | Matrix → Mattermost |
|---------|:-------------------:|:-------------------:|
| Messages with formatting (Markdown ↔ HTML) | ✅ | ✅ |
| Edits | ✅ | ✅ |
| Deletions / redactions | ✅ | ✅ |
| Threads / replies | ✅ | ✅ |
| Reactions (4,400+ emoji) | ✅ | ✅ |
| File, image, audio and video attachments | ✅ | ✅ |
| @-mentions (`m.mentions`) | ✅ | ✅ |
| User display names and avatars | ✅ | ✅ |
| Membership (join and leave) | ✅ | ✅ |
| One identity on both sides (`/matrix link`, double puppeting) | ✅ | ✅ |
| Creating rooms for channels, and channels for rooms | ✅ | ✅ |
| Teams as Matrix spaces | ✅ | — |
| Name, topic, archiving and pinned messages | ✅ | ✅ |
| Typing notifications | ✅ ¹ | ✅ |
| Calls: who started, who is in, join link, ended (audio and video are not relayed) | ✅ | ✅ |
| Presence and status | ✅ ¹ | ✅ |
| Read state | ✅ ¹ | ✅ ¹ ² |
| Direct and group messages (`/matrix dm`) | ✅ ³ | ✅ ³ |
| Polls started in Matrix: tally, and voting with a number reaction | ✅ | ✅ |
| Stickers and locations | — | ✅ |
| End-to-end encrypted rooms | ✅ ⁴ | ✅ ⁴ |

¹ Turn on **Sync Typing, Presence and Read State**. ² For people who linked
their accounts. ³ Turn on **Bridge Direct Messages**; each person then agrees
with `/matrix dm on`. ⁴ Turn on **Bridge Encrypted Rooms**; see
[docs/ENCRYPTION.md](docs/ENCRYPTION.md).

Not bridged: the sound and picture of a call (people join each other's calls
with a link instead).

Loop prevention is built in: every bridged message is tagged on both sides and
echoes are dropped.

The authoritative, test-enforced list is [docs/CAPABILITIES.md](docs/CAPABILITIES.md):
the end-to-end suite probes every capability, including the gaps, so the
document can never drift from what the bridge does. Planned work to close the
gaps and to integrate deeper on both sides is in [docs/ROADMAP.md](docs/ROADMAP.md).

## Requirements

- Mattermost server 10.7.1 or newer. Shared Channels (Connected Workspaces,
  Professional/Enterprise) is optional; it adds attachment and profile-image
  sync through Mattermost's own sync framework. Without it the bridge runs in
  hooks-only mode and still bridges everything in the table above.
- A Matrix homeserver that supports Application Services. Tested on Synapse and
  Tuwunel (which does not pass on presence from Matrix); see
  [docs/HOMESERVERS.md](docs/HOMESERVERS.md).
- Network access from the Mattermost server to the homeserver's client API,
  and from the homeserver to the Mattermost site URL.

## Quick start

### 1. Mattermost side

1. Download the plugin from the
   [releases page](https://github.com/hanthor/mattermost-plugin-matrix-bridge/releases):
   the `linux-amd64` file for most servers, `linux-arm64` for ARM ones. Upload it in
   **System Console → Plugins → Plugin Management**. If uploads are off, set
   `PluginSettings.EnableUploads` to `true` in Mattermost's configuration. If the
   upload fails with "413 Request Entity Too Large", raise `client_max_body_size`
   in your proxy.
2. Open **System Console → Plugins → Mattermost bridge for Matrix** and set:
   - **Matrix Server URL**: the homeserver's client API URL as seen from the
     Mattermost server, e.g. `https://matrix.example.com`.
   - **Matrix Server Name**: only if the domain in your Matrix user IDs differs
     from the URL hostname (e.g. `example.com` for `@alice:example.com`).
   - Click **Regenerate** for both the **Application Service Token** and the
     **Homeserver Token**.
   - Turn on **Enable Message Sync** and **Save**.
3. Click **Download Registration File**. It contains the two tokens, the
   plugin's callback URL (`<site URL>/plugins/com.mattermost.plugin-matrix-bridge`)
   and the user namespace the bridge owns.

### 2. Matrix side

1. Copy the downloaded `mattermost-bridge-registration.yaml` to your
   homeserver, e.g. `/data/mattermost-bridge-registration.yaml`.
2. Reference it from `homeserver.yaml`:

   ```yaml
   app_service_config_files:
     - /data/mattermost-bridge-registration.yaml
   ```

3. Restart the homeserver. Synapse logs `Loaded application service` on
   startup; it will deliver events, typing and presence to the plugin and let
   the plugin act as `@_mattermost_*` users.

### 3. Verify and connect a channel

In any Mattermost channel:

```
/matrix help                           # the commands you can use here
/matrix test                           # checks URL, tokens and appservice permissions
/matrix create                         # create a Matrix room for this channel
/matrix map #room:example.com          # or bridge an existing room (bot must be able to join)
/matrix list                           # show all mappings
/matrix unmap                          # stop bridging this channel
```

People who use both networks can link their accounts with `/matrix link`
and, optionally, let the bridge post as their own Matrix account; see
[docs/COMMANDS.md](docs/COMMANDS.md#identity-matrix-link-and-matrix-unlink).

New public and private channels get a Matrix room automatically, and new teams
get a Matrix space. See [docs/COMMANDS.md](docs/COMMANDS.md) for every command.
Bridging commands require permission to manage the channel; commands that
affect the whole server require a system administrator. `/matrix help` shows
each person the ones they can use.

### Upgrading

Read the [changelog](CHANGELOG.md), then upload the new file the same way.
Mattermost replaces the running version and keeps the settings, room mappings and
linked accounts. Matrix messages sent during the switch arrive afterwards;
Mattermost messages posted in those few seconds are not bridged, so choose a quiet
moment.

## Configuration reference

| Setting | Description |
|---------|-------------|
| Matrix Server URL | Client API URL of the homeserver. |
| Matrix Server Name | Domain of Matrix user IDs when it differs from the URL hostname. |
| Application Service Token | Token the plugin uses to act as ghost users. Goes into the registration as `as_token`. |
| Homeserver Token | Token the homeserver presents to the plugin. Goes into the registration as `hs_token`. |
| Enable Message Sync | Master switch for both directions. |
| Bridge Direct Messages | Allows private conversations across the bridge for people who agree with `/matrix dm on`. Off by default. |
| Sync Typing, Presence and Read State | Shows typing, status and read receipts in Matrix, and marks channels read for linked people. Off by default. |
| Bridge Encrypted Rooms | Reads and writes end-to-end encrypted rooms. Off by default; see [docs/ENCRYPTION.md](docs/ENCRYPTION.md). |
| Calls | Announces calls on both sides (default), or also lets `/matrix call` start calls both sides can join, or is off. |
| Element Call URL | Address of your Element Call, for `/matrix call`. See [setting up calls](docs/CALLS_AND_MIRROR_MODE.md#setting-up-calls-both-sides-can-join). |
| Element Web URL | Your Element, for links that open a room. Uses matrix.to when empty. |
| Matrix User Prefix | Prefix of Mattermost accounts created for Matrix users (default `matrix`). |
| Matrix Rate Limiting | How aggressively the plugin throttles requests to the homeserver. |
| Mirror Mode (experimental) | Takes over a dedicated homeserver and creates real `@username` accounts instead of ghosts. See [docs/MIRROR_MODE_SETUP.md](docs/MIRROR_MODE_SETUP.md). |

## Development

```bash
make dist          # build server, webapp and the plugin bundle
make test          # Go and webapp unit tests
make check-style   # golangci-lint and eslint
make e2e           # Complement end-to-end suite (Docker required)
make e2e-shard SHARD=2/4   # one part of it, as CI runs it
make walkthrough   # regenerate the docs/WALKTHROUGH.md screenshots in a browser
./scripts/local-setup.sh   # Mattermost + Synapse + Element with the plugin installed
```

- [docs/WALKTHROUGH.md](docs/WALKTHROUGH.md): a screenshot tour from install
  to identity linking, regenerated automatically from the current code.
- [LOCAL_DEVELOPMENT.md](LOCAL_DEVELOPMENT.md): the Docker Compose dev stack.
- [e2e/README.md](e2e/README.md): the end-to-end suite, which deploys Synapse
  through [Complement](https://github.com/matrix-org/complement) and a real
  Mattermost server, then exercises every bridged feature in both directions.
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): components, data flow and
  storage layout.

Regenerate emoji mappings with `make generate-emoji` and Go mocks with
`make mock`.

## Troubleshooting

- Something does not work and you do not know why: a system administrator can
  run `/matrix doctor` in the channel. It checks the setup and says what to fix.
- `/matrix test` fails: check that the Mattermost server can reach the Matrix
  Server URL and that `as_token` in the registration matches the plugin.
- Matrix → Mattermost does nothing: the homeserver must be able to reach the
  Mattermost **Site URL**. Check the homeserver log for appservice delivery
  errors; the plugin answers `401`/`403` when `hs_token` does not match.
- Ghost users have the wrong domain: set **Matrix Server Name** to the
  homeserver's `server_name`.
- Enable the plugin's debug logging (System Console → Logging) or set
  `MM_MATRIX_LOG_FILESPEC` to write every received appservice transaction to a
  file.

## Support

- [GitHub Issues](https://github.com/hanthor/mattermost-plugin-matrix-bridge/issues)
- [Matrix specification](https://spec.matrix.org/)
- [Mattermost plugin documentation](https://developers.mattermost.com/integrate/plugins/)

## License

Apache License 2.0 - see [LICENSE](LICENSE).
