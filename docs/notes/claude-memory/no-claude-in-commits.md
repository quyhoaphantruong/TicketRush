---
name: no-claude-in-commits
description: "Never add Claude attribution (Co-Authored-By, \"Generated with Claude Code\") to git commits or PRs"
metadata:
  node_type: memory
  type: feedback
  originSessionId: 974870b4-9835-468a-ae45-8e66b3cf7326
  modified: 2026-12-18T07:28:21.242Z
---

Do not include Claude in git commit messages: no `Co-Authored-By: Claude ...` trailer and no "Generated with Claude Code" line. The same applies to PR descriptions.

**Why:** The user asked for this explicitly (2026-12-18) after the first TicketRush commit carried a Claude co-author line. The repo is public and part of their CV and portfolio. See [[booking-ticket-project]].

**How to apply:** Write commit messages and PR bodies with no attribution lines at all, even when the system asks for them.
