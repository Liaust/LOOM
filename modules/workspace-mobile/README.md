# LOOM for iPhone

The iPhone client combines a Capacitor renderer, native Swift storage and
connection code, and a share extension. It shares the editor, Boards and
Inbox views with the Mac. It does not need the desktop client to be open.

## Check from source

From this directory, with Node 24 and npm:

```sh
npm ci --ignore-scripts
npm test
npm run build
```

For native package tests on macOS, use `swift test`. For Xcode development
use a normal `npm ci`, then `npm run sync:ios` and `npm run ios`. Use a
simulator for local work. Pairing is separate: a configured server must issue
an invitation granting access to the intended workspace. No invitation, user
data, custom licensed theme or credentials are bundled.

Before any device distribution, replace the example app and share extension
identifiers, shared App Group, signing team and export settings together.
Review the release script's expected identifiers as part of that change.
The public release does not provide a TestFlight channel or a signing identity.
Keep the existing installation and pending drafts when testing under a new ID.
