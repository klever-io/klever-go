# Running a node that indexes to Elasticsearch

This applies to nodes with `elasticSearchConnector.enabled: true` in `config/node/external.yaml`.

## How indexing works

The node writes blocks to Elasticsearch in order, one at a time. A write that fails is retried until it succeeds. Nothing is skipped, because a silent gap would leave wrong totals with no sign of which blocks are missing.

Blocks and events wait in a queue that holds `indexerCacheSize` entries (100 by default). When the queue is full, the node waits to hand over the next block, so it stops following the chain until indexing catches up. **The queue is only in memory: restarting the node loses every block in it.**

## Metrics

| Metric | Meaning |
| --- | --- |
| `klv_indexer_stalled` | 1 while Elasticsearch refuses a document, 0 otherwise |
| `klv_indexer_queue_length` | blocks and events waiting to be indexed |
| `klv_indexer_queue_capacity` | the length at which the node stops following the chain |

The metrics are updated every 5 seconds.

Alert when `klv_indexer_stalled` is 1, and when the queue length stays above half of its capacity. The second alert also covers an Elasticsearch that is slow or unreachable, which does not set `klv_indexer_stalled`.

## When indexing stalls

Elasticsearch can refuse a document because of its content, for example when a field does not match the type in the index mapping. Sending it again cannot help until the cause is fixed. The node then:

- sets `klv_indexer_stalled` to 1;
- logs one error that starts with `indexing has stopped`, with every rejected document as `index/id`, the reason Elasticsearch gave for the first one and, for a block, its nonce;
- keeps retrying every 3 seconds.

To clear it:

1. **Do not restart the node first.** The queued blocks would be lost from the index.
2. Read the reason in the error and fix it in Elasticsearch, usually in the settings or the mapping of that index.
3. Wait for the next retry. The node logs `indexing resumed`, `klv_indexer_stalled` returns to 0 and the queue drains in order.

If the same block then stalls on other documents, a new error is logged for those.

## Temporary failures

An unreachable cluster, a timeout, or a 429 or 5xx answer is retried in the same way, with a `could not index item (will retry)` warning each time. It does not set `klv_indexer_stalled`, and it needs no action on the node once Elasticsearch is back.

A 403 is retried in the same way, but it usually needs a fix in Elasticsearch: the index is blocked for writes, or the node's user may not write to it. `klv_indexer_stalled` stays 0, so watch the queue length and the warnings.

## Claimable rewards

An account document in the `accounts` index holds its claimable KLV rewards in two fields:

- `allowance`: the amount stored in the account.
- `pendingRewards`: the validator and delegation rewards not yet moved to the account. They grow at each epoch without a transaction.

The total an account can claim is `allowance + pendingRewards`. The node gives the same total, read from its current state, at `/address/:addr/allowance`.

`pendingRewards` is written with every account document. It is also refreshed for all accounts with pending rewards one block after each epoch start. The state is read in the background, so block commits don't wait for it. If the state cannot be read, the node logs an error and the values stay as they are until the next epoch.

Documents indexed by an older version hold the total in `allowance` and have no `pendingRewards`. The first refresh after the upgrade corrects those with pending rewards; after it, a missing `pendingRewards` means 0. Upgrade all the nodes that write to the same Elasticsearch together: an older node writes the total to `allowance` again.

The websocket account events carry the same two fields, with the same meaning.

If state pruning is enabled for accounts or KApps, it pauses from the epoch change until the refresh has read the state. While Elasticsearch is unreachable the refresh waits in the queue, so the pause lasts as long. With the default `indexerCacheSize` this is harmless, because the node stops following the chain long before `pruningBufferLen` is reached. With a queue of tens of thousands of entries, a long outage can leave old state on disk that is never pruned.
