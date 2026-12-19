---
name: booking-ticket-project
description: "User is rebuilding a ticket-booking pet project from scratch (old one lost in a PC reset, Dec 2026) to learn AWS, Kubernetes, Go, and microservices system design"
metadata:
  node_type: memory
  type: project
  originSessionId: 974870b4-9835-468a-ae45-8e66b3cf7326
  modified: 2026-12-06T22:32:15.412Z
---

The user lost the earlier booking-ticket project when they reset their PC, and restarted it on 2026-12-07 in C:\Users\quyho\Downloads\pet-projects.
Goals: practice AWS, learn Kubernetes, write it in Go, and practice system design (microservices, scaling, consistency). They also use it to practice system design.

**Why:** It is a learning project, so explaining the reasoning and trade-offs matters as much as working code.
**How to apply:** Start locally (docker compose, then kind) and only go to AWS when needed, because of cost. Push to a remote git repo early so nothing is lost again. Have the user write design docs and ADRs before coding each phase.

**Open TODO (2026-12-18):** the user wants to fix the "expired hold blocks the same user until the sweeper runs" gap in the inventory service later. The details and the fix are in services/inventory/README.md under "Known issues". Bring it up when they return to inventory work.
