# LOOM roadmap

See [current state](STATE.md) for what v0.10.0 covers. These priorities describe
direction, not release dates or promised platforms.

1. Make a fresh source build and an empty workspace easier to configure and
   verify without assuming an existing installation.
2. Improve the capture-to-result path: clear pending states, useful errors when
   a location is unavailable, and a result another session can trace to the
   original. Test with small, reproducible examples.
3. Improve file and support workflows where there is evidence of a concrete
   gap. Preserve original files, pending edits, and recovery history. Make
   coverage limits and recovery checks visible without assuming a backup is
   restorable.
4. Evaluate client targets, integrations, and focused search use cases
   separately against tested setup and access boundaries.

Keep files usable without indexing. Keep native runtimes responsible for
execution and schedules. Avoid requiring a registry or another service to do
work that already fits an ordinary folder.
