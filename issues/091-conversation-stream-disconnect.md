# [ISSUE-091] Conversation execution depends on the initiating event stream

**Status:** resolved
**Severity:** high
**Component:** conversation / streaming
**Found:** 2026-12-07
**Resolved:** 2026-12-07

## Summary

The current node conversation API used the HTTP request context and stream
writes for prompt dispatch and completion. Disconnecting could prevent dispatch
or leave the session observer waiting for a terminal transcript marker.

## Resolution

After authorization and session setup, Manager owns conversation execution and
releases the tunnel claim when the work ends. The initiating HTTP response
reads a bounded event buffer. A closed or slow response can stop consuming
events while the prompt, approval handling, and terminal history continue.
The session observer can replay the durable reply and its completion marker.
Manager acknowledges turn start after successful prompt dispatch.

Regression coverage exercises request cancellation after dispatch, failure
writing the first event, and the response buffer's slow-reader behavior.
