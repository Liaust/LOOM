# LOOM desktop source

The Electron client edits regular files and keeps local drafts. The release
contains source, not a configured account, signed application or update feed.

## Check the renderer

From this directory with Node 24, run `npm ci`, `npm test`, then `npm run build`.
These steps do not connect to a server. CI may use `npm ci --ignore-scripts`
for renderer-only checks; use a normal install to launch Electron.

## Run on a Mac with a configured host

First follow [the server prerequisites](../../docs/operations/installation.md).
The SSH alias must already work in batch mode, with a known host key,
permission to forward to the daemon socket at `/run/loom/loomd.sock`, and
access to a disposable workspace. From the repository root:

```sh
go build -o .loom-acceptance/workspace-desktop-v1/loom-workspace-fs ./cmd/loom-workspace-fs
cd modules/workspace-electron
LOOM_FILES_SSH_HOST=my-test-host npm start
```

Replace the example alias. Use a fresh workspace, not a production database
or an existing offline replica. The source app uses `LOOM Files Source` under
Application Support and `~/loom-source-workspace` for its working copy.
Keep those until pending edits have been accepted. If you set
`LOOM_FILES_LOCAL_ROOT`, use a separate ordinary folder you control.
The packaged client's signing configuration and private themes are not supplied.
