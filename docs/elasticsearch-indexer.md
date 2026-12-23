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

`allowance` in the `accounts` index and in the websocket account events is the amount stored in the account. It does not include pending validator and delegation rewards, which grow every epoch without a transaction. For the current claimable total, call `/address/:address/allowance` on the node.

Nodes before this change added the pending rewards to `allowance`. Those documents keep the old value until the account is next indexed.

## Filling the index with import-db

A node started with `--import-db` replays the blocks of an existing database and indexes them as it goes.

- **KLV and KFI documents** change on every block and only hold the current state, so an import writes them every 100 blocks, and once more before the node stops at the end of the import or at `--sync-until`. If you stop the node yourself, they may be up to 100 blocks behind until indexing resumes. A node that follows the network writes them on every block.
- **If you stop an import yourself**, the blocks still queued for Elasticsearch are lost, up to `indexerCacheSize` items and the block being committed. The import resumes after them, so they stay missing from the index. To index them, start the import again with an empty working directory, or with a copy of it from before those blocks.
- **At the end** the node waits up to 5 minutes until the last block is replayed and every block is indexed. If that is not enough, for example because Elasticsearch does not answer, or if you interrupt the wait, it exits with the error `the index lacks the last blocks of the import`.
- **Check the last block** after an import that ended with `importComplete`: compare the last indexed block with the last block of the source. The last 1,000 blocks of a database copied from a running node may be only partly written, so if a block or a transaction is missing there, the import ends as complete at the block before it.
- **`storagePruning` in `config.yaml` must match the node that made the database.** With other settings the import finds only part of the blocks or transactions. If the source lists a block 1,000 or more after the missing one, it ends with `import stopped: the import source database is incomplete`, and the index holds only the blocks before that one.
- **`index.translog.durability: async`** on the indexes makes an import faster, because Elasticsearch no longer waits for the disk on every write. If Elasticsearch itself crashes, the last seconds of writes are lost without an error on the node, so use it only for an import that can be repeated, and set it back to `request` afterwards.
