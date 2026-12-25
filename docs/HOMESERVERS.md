# Homeserver compatibility

The bridge is developed and tested against **Synapse**. Because it speaks the
standard appservice API, other homeservers can work; this page records what has
been checked.

## Test images

The end-to-end suite uses [Complement](https://github.com/matrix-org/complement)
images. The researched options:

| Homeserver | Complement image | Verdict |
|---|---|---|
| Synapse | `complement-synapse` (official) | The default. Everything is tested here. |
| Tuwunel | Built here ([`e2e/homeservers/tuwunel`](../e2e/homeservers/tuwunel)) | Usable: it reads the appservice registrations Complement provides and its production binary fits a thin Debian image. |
| Dendrite | Official image has no appservice hook | Would need a wrapper; the project is in maintenance mode. |
| conduwuit | None | Archived; Tuwunel is its successor. |

Run it with `make e2e-tuwunel`.

## Results on Tuwunel

`make e2e-tuwunel` (also a CI job) runs the whole suite. After the fixes below,
every test passes except the one skipped for the reason listed. The version
tested is 2.1.1.

Fixed in the bridge: it recognised "already in the room" by Synapse's error
text, so inviting someone who was already joined failed on Tuwunel. It now
reads the person's membership.

Fixed in the test setup, not the bridge:

- **Typing.** Complement writes the registration with `push_ephemeral`;
  Tuwunel reads the spec's `receive_ephemeral` (the registration the plugin
  offers for download has it). The Tuwunel image adds it at start.
- **Outage test** read the room with a start token (`from=s0`) that Tuwunel
  rejects; it now reads back from the end of the room.
- **Delivery at start.** The homeserver starts before Mattermost does, so its first
  delivery fails. Tuwunel then waits up to five minutes before trying again, and it
  remembers that Mattermost's name did not resolve. The test server's configuration
  shortens the wait and turns off the DNS cache. This can happen on a real server
  too, for example when Docker Compose starts Tuwunel first: if `/matrix doctor`
  says the homeserver cannot reach the plugin, restart Tuwunel once Mattermost is
  up. Events that waited are then delivered.
- **Moderation test** waited on a sync that matched at once; it now waits on the
  account's membership.

Fixed in the bridge because Tuwunel's timing showed it: a message posted in a new
channel while its room was still being created was lost. It now waits for the room.

Skipped, with the reason:

| Test | Reason |
|---|---|
| `TestPresenceFromMatrix` | Tuwunel does not push presence to appservices (only typing and read receipts), so Matrix presence cannot reach Mattermost. A Tuwunel limit. |

Encrypted rooms work on Tuwunel in these tests, key backup and history import
included. Calls through Element Call and mirror mode with shared login are only
tested against Synapse.

## Mattermost versions

CI runs the full suite on each of these:

| Server | Why |
|---|---|
| 12.1.0 Enterprise image, no license | The current release. |
| 10.7.1 Enterprise image, no license | The oldest server the plugin declares (`min_server_version` in `plugin.json`). |
| 12.1.0 Team Edition image | No enterprise code at all. |

Shared Channels needs a license and is only exercised when `E2E_MM_LICENSE` is
set.

## Not covered

- Dendrite and other homeservers.
