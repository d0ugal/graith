---
title: "Design Doc: Updating a Session Model"
authors: Graith contributors
created: 2026-12-18
status: Implemented
reviewers: (none yet)
informed: (TBD)
issue: https://github.com/d0ugal/graith/issues/2995
---

# Updating a Session Model

Store a model from `gr update --model` so an existing session uses the selection on its next launch.

## Background

Graith persists the selected model at creation. Resume and restart both expand the model through the agent's configured launch arguments. When a session has no stored model, launch uses the agent's configured default, if any.

## Problem

A model switch made inside a running agent does not update Graith's session state. The agent can return to its previous model on restart.

## Goals

- Validate and persist model updates alongside other session metadata.
- Keep the running process active and pass the new selection through the existing launch adapter.
- Preserve launch defaults for sessions with an empty stored model.

## Platform support

The CLI exposes the flag. iOS and macOS gain the optional fields in their shared wire models. Their existing session inspectors consume session metadata. Model editing controls are outside the scope of this change.

## Proposals

### Proposal 0 — Do Nothing

Users can choose a model when creating a session or switch it in the agent after each launch. Neither workflow saves a new selection on an existing Graith session.

### Proposal 1 — Extend the metadata update (Recommended)

Use an optional model field in the update request. An omitted field leaves the stored model alone. An explicit empty value clears the stored selection so the existing default resolution applies. Agents that require an explicit selection reject an empty value.

Model updates use a distinct control request so an older daemon rejects the entire edit before applying any other metadata fields.

The daemon validates against its current agent settings using the same validators as creation. Provider calls run outside the session-manager lock. The daemon rechecks authorization and the agent configuration before applying the update and rejects model updates while a launch is being prepared. That keeps a failed launch from rolling back a concurrent model update.

### Proposal 2 — Add an override to restart and resume

Launch flags could accept a new selection, but users would need to launch the session to save it. A metadata update can be staged while the session runs.

## Other Notes

### Testing

Cover the update command and wire response, rejected model values, durable state, and recorded launch arguments after restart and resume.
