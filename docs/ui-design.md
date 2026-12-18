# UI design

The web UI is one quiet screen that shows your network and nothing else until you act. Everything else (a peer's files, a transfer's details, history, node internals) opens on demand in a sheet, drawer or popover and closes again.

References: five shots chosen by the team (Pinterest, stored outside the repo in `ui-refs/user/`): a phone transfer sheet with a device-to-device illustration and a "Transfer details" key-value card, two upload modals with a dashed drop zone, a glossy folder illustration and file rows with type badges, a storage card with a segmented bar, and an embossed drop tile.

## Rules

- Progressive disclosure. The home screen holds your device, the peers around it and one way to add a peer. No form, table or stat is visible until it is needed.
- Light surfaces on a soft grey canvas (`#f2f2f3`), white cards with 24 to 28 px radius and large, soft, low-opacity shadows. Dark theme follows `prefers-color-scheme` with the same structure.
- Black pill for the primary action, light grey pill for the secondary, one action per moment.
- Grey 13 px meta text under 15 to 17 px names. Inter for text, JetBrains Mono only inside detail cards for PIDs and hashes.
- Colour only carries meaning: green progress and verified, red failed, amber retrying, pastel blue, pink and violet for file types and the history bar.
- Illustrations are drawn in SVG and CSS (device line art, glossy folder, file badges), never stock images.
- No visible scrollbars. Scroll areas hide them and fade their edges.
- Every interaction answers within 100 ms: hover lift, press scale 0.97, drop-target glow, sheet spring, progress easing, checkmark draw on verify, countdown ring on offers. All of it stops under `prefers-reduced-motion`.

## Screen map

| Surface | Opens from | Holds |
|---|---|---|
| Home | always | your device at the centre, peers as device illustrations on a dotted orbit, "Add by address" text link |
| Peer sheet (right drawer) | click a peer | drop zone to send, the peer's shared files with Download on each row |
| Transfer sheet (bottom sheet) | the transfer pill, or a new transfer | device-to-device art with moving dots, progress, "Transfer details" card (time left, speed, size, worker PID, SHA-256), Cancel |
| Transfer pill | any active transfer | "2 transfers · 64%" floating at the bottom centre |
| Offer modal | an incoming push | sender, file and size, countdown ring for the 60 s TTL, Decline and Accept |
| History drawer | clock icon, top right | sent/received segmented bar, rows with state and short hash |
| Node popover | your device or name chip | name, TCP and UDP ports, PID, PPID, live state, refresh |

## States

Every surface has its empty, loading, error and done states:

- Home: searching (no peers yet, pulsing rings with "Looking for devices on this network"), peers present, connection lost (a slim banner "Reconnecting to the node").
- Peer sheet: loading files, no shared files, listing failed, drag over, drop accepted.
- Transfer: waiting for accept, handshaking, transferring, verifying, completed and verified, hash mismatch, failed, retrying, cancelled.
- Offer: incoming, expired, accepted, declined.
- History: empty ("Nothing sent or received yet"), filled.
