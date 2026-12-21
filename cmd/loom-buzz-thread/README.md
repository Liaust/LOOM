# Inspect a recorded Buzz reply batch

An installation-specific operator prepares a protected JSON object
containing the original `root`, `box_id`, and `assignment_id`. The operator
supplies the channel and verified participants to `loom-buzz-thread inspect`.
The command opens the existing `threads.db` in its owner-only directory as a
read-only archive.

A receipt gives the root ID and the recorded active claim, including the
successor assignment ID if one was recorded and the exact saved reply bodies.
Keep these receipts private. Read the original Buzz thread and the assignment
owner's proposal or output when determining whether a person still needs a
follow-up.
