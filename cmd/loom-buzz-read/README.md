# Read the private Buzz archive

This retained reader is for an existing installation, not a way to create a channel.
The site-specific operator first verifies the established private channel. Inside
that relay's network namespace it invokes `loom-buzz-read read` with the
existing human signer, or `loom-buzz-read thread` with the existing service
signer. The command accepts one JSON object over protected stdin. Required
fields are `signer_hex`, `peer_pubkey`, and `channel`. Thread reads additionally
require `parent`, the full signed root event ID.

The reader queries the pinned loopback relay. It uses `LOOM_BUZZ_SIGNED_HOST`
as the signed origin when set and verifies message signatures, channel and
participant scope before returning JSON. An incomplete thread fails the read.
Keep both stdin and stdout private.
