# dbslim

Writes a smaller copy of a stopped node's database. The copy keeps every block, transaction and log, so it still works as an `--import-db` source and as a database to start a node from.

```
$ dbslim --source /etc/db/node2/db/108 --output /etc/db/node2-slim/108

FLAGS:
   --source value         Database directory of the stopped node, the one that holds Static
   --output value         Directory to create for the smaller copy
   --keep-blocks value    How many recent blocks to keep the account state of (default: 100)
   --keep-metrics value   How many recent blocks to keep the status metrics of (default: 10000)
```

## What changes in the copy

| Database | In the copy |
| --- | --- |
| `Static/AccountsTrie/MainDB` | only the state of the latest block, and of the recent blocks the source still holds in full |
| `Static/*/TrieSnapshot` | only the newest snapshot |
| `Static/*/EvictionWaitingList` | left out: a node only reads the entries it wrote since it started |
| `Static/StatusMetricsStorageDB` | only the last records |
| everything else | copied as it is |

A node started from the copy cannot answer account queries at older blocks.

## Before you run it

- **Stop the node.** A database in use is refused, after about 10 seconds of retries.
- **Free space:** the output needs room for the full block history. The source is only read, never changed or deleted.
- **Memory:** the hash of every kept state node is held in memory.

The output is written to `<output>.partial` and renamed once every state node in it was read back and matched its hash. If the run fails, the partial directory is removed. If the run is killed, remove it by hand.

Start a node from the copy and let it pass an epoch change before you replace the original.
