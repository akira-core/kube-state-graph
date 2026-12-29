# Design

## Context

Every upstream query passes a per-store guard: result cache, coalescing of concurrent misses, concurrency slot, client. client_golang reports a `429` as an error whose type carries no status code.

## Goals / Non-Goals

**Goals:** survive a store that is full for a short time, without adding load to a store that is full for long, and with time left to answer without the data that could not be read.

**Non-Goals:** retrying `5xx`, timeouts or broken connections; following `Retry-After`; adapting the concurrency limit; a retry of the whole request.

## Decisions

**The retry sits above the coalescing, once per caller.** A shared query runs under the latest deadline of its callers. A first version retried inside it, and a caller with an earlier deadline then waited into its own timeout where it had got the rejection at once. Now every caller decides on its own deadline. The callers of one shared query are handed the same rejection with the same random spread and attempt number, so those that go on pause equally long and share the next attempt. A retry in the client would miss an embedder's own `Querier`.

**The slot is free during the pause.** The first version held it, so that a full store would not get another query of the same process in its place. With a store that rejects only its expensive optional queries, and at once, the paused reads of eight concurrent builds then kept the slots from required reads, and half the builds timed out. Freeing the slot sends a store that is full a few more queries, which it rejects without evaluating them.

**The time a rejection took decides whether there is time for another.** A store that queues for 10 seconds before it rejects will do so again. A fixed minimum would have to assume the store's queue time; the measured one fits a store that rejects at once as well.

**An optional read gets a third of the time left.** The rule above covers the next rejection, not a slow answer or the reads that follow. A read rejected at once and then answered slowly used up the 15 seconds, and a graph without container images became a `504`. The build therefore marks the reads it can do without (`promql.OptionalRead`), and their retries end with the original rejection while there is time to go on. The share bounds how long that caller waits, not the shared query, because the store's evaluation timeout is fixed when the query is sent and another caller may join with more time. With 60 seconds and a 10-second queue a third still allows one retry. Not retrying these reads at all would be simpler, but they are the ones a full store rejects most, and a graph without them is what the user sees.

**Two retries.** In a simulation with a 60-second context and a store filled by another client, no build survived 25 seconds without retries, about half did with one, and all did with two. Five gave nothing more. The simulation covers required reads only. Under steady overload no number of retries helped.

**`Retry-After` is ignored.** VictoriaMetrics sends the constant 10, usually after the query has already queued that long. A random pause of 0.5 to 2 seconds separates queries that were rejected together, and the store's own queue does the rest.

**The `429` is recognised by client_golang's message.** `v1.Error` has the type `client_error` and the message `client error: 429`, and nothing else. Recording the status in a transport would work for this module's client only, not for an embedder's. A test sends a real `429` through the real client, so a library update that changes the message fails it.

## Risks / Trade-offs

- [A permanently full store takes up to three times as long to fail an embedder without a deadline] → the bound is small, documented, and can be disabled.
- [A new optional read is not marked, and its retries fail the build] → the rule is in `.claude/rules/upstream-queries.md`; tests fail when a mark is lost.
- [A filtered graph reads the service graph after the topology, so the third a retry may take is time that read no longer has] → it fails only when the later required reads need more than about two thirds of the deadline; documented. A smaller share would allow no retry at 60 seconds and a 10-second queue.
- [Retries hide an overloaded store] → a counter per backend and a Warn for every retry.
- [Every attempt counts in the failure metric, so a query that succeeded on a retry still raises it] → it counts upstream requests, as before; documented beside the retry counter.
