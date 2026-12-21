# Project Workflow

Read current state and the relevant task, not every project document. Keep
context concise and update it after meaningful changes. Features and decisions
may have their own files when useful; they are not mandatory for ordinary edits.

## Coding And Worktrees

Check the actual branch and existing edits; preserve work by other agents.
Use a native worktree only when independent work benefits from isolation.
The native harness owns its worktrees, threads and cleanup. Opening a
worktree elsewhere does not transfer ownership. Load relevant instructions
only when needed. LOOM does not manage a second set of worktrees.

Git worktrees contain tracked files at the selected revision, not necessarily
uncommitted edits. If this project's context is inside that repository it travels
with the checkout. Otherwise the coordinator supplies relevant parent-project
context and source references in the task handoff, not a second canonical copy.

Workers update assigned source and report results with focused check evidence.
The coordinator integrates shared STATE/ROADMAP changes; branch-local completion
is not automatically integrated project truth. The creating harness owns cleanup.

For a useful saved-conversation handoff, record its exact thread ID, host, actual
cwd and role in `.project/CONVERSATIONS.md`. Use the creating harness's returned
ID or trusted explicit context; unknown stays unknown. Interactive coding chats
and scheduled verification conversations are distinct. This is a handoff index,
not transcript storage, a second session manager or proof of a Desktop project.

## Context And Decisions

Keep durable decisions with the project and cite the original evidence.
Check the source before relying on a summary; distinguish proposals from
accepted decisions. Project context alone does not authorize deployment.
Read files directly. Use Knowledge SQL for structured facts and relationships
when useful, not as a required second record. A folder needs no enrollment.
