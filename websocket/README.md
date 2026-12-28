# Klever Node WebSocket API

## Connecting

Open a WebSocket connection to:

```
ws://<node-host>:<port>/subscribe
```

Immediately after the connection is established, send an initial JSON message to declare your subscriptions:

```json
{
  "addresses": ["klv1abc...", "klv1def..."],
  "subscribed_types": ["blocks", "transactions", "accounts", "user_transactions", "logs"]
}
```

| Field | Description |
|---|---|
| `addresses` | List of Klever addresses to watch for address-specific events. |
| `subscribed_types` | List of event types to subscribe to (see Subscription Types below). |

If any type in `subscribed_types` is invalid, the server responds with an error and closes the connection:

```json
{"error": "invalid subscription type: bad_type"}
```

---

## Subscription Types

| Type | Requires Addresses | Description |
|---|---|---|
| `blocks` | No | Receive every new block as it is produced. |
| `transactions` | No | Receive all transactions globally. |
| `accounts` | Yes | Receive account state changes for the specified addresses. |
| `user_transactions` | Yes | Receive transactions where the specified addresses appear as sender or receiver. |
| `logs` | Yes | Receive smart-contract execution logs/events for the specified contract addresses. |

- `blocks` and `transactions` are global subscriptions and do not require any addresses.
- `accounts`, `user_transactions` and `logs` are address-specific. You must provide at least one address for them to deliver events.
- You can combine any types in a single connection.
- `logs` filters by every address a log entry is relevant to: the entry's own address (the invoked contract, or the *sender* for a deployment — see `contractId` below) plus each individual event's own address (usually the contract that wrote the event, but for node-generated system logs it can be a wallet: the sender of a call that fails in the VM, whose `internalVMErrors` event carries the sender — so a wallet subscribed to `logs` also receives those failed calls and its own deploys). A wallet's transfers do not reach it: a payment sent with a contract call writes no event, a call that fails before it reaches the VM (for example, because the attached payment fails) or that times out writes no log, and a `KleverTransfer` event carries the contract that made the transfer as its address and the recipient only in `topics`, which are not matched. Use `user_transactions` to follow a wallet's transfers. A subscriber to a nested cross-contract call's inner contract is reached only if an event carries its address: one it writes itself, or an event the node writes for a transfer it makes (`KleverTransfer`, or `transferValueOnly` for KLV attached to a call); a subscriber to a just-deployed contract's own address is reached through the deploy event, which carries it. Each client receives a given entry at most once, under the first address it watches in this order: the entry's own address first, then the event addresses in event order.

### Known Limitations / Future Extensions

- `logs` filtering is by contract address only; there is no per-event-identifier or per-topic filtering yet. A subscriber receives every log entry for a watched address regardless of which event was emitted.
- There is no historical log replay or backfill over WebSocket; `logs` (like every other subscription type) only delivers events produced after you subscribe.

---

## Receiving Push Events

After subscribing, the server pushes events as JSON messages:

```json
{
  "type": "blocks",
  "address": "",
  "hash": "",
  "data": { ... }
}
```

| Field | Description |
|---|---|
| `type` | The event type (`blocks`, `transactions`, `accounts`, `user_transactions`, `logs`). Matches the subscription type token. |
| `address` | The relevant address (populated for address-specific events, empty for global). For `logs`, this is the first address your subscription matched on, checking the entry's own address first and then its events' addresses in event order (see Subscription Types above) — not necessarily `data.address`. Each entry is delivered to a client once, even if several of its addresses are watched. |
| `hash` | The transaction hash (populated for transaction-related events and for `logs`, empty otherwise). |
| `data` | The event payload (block data, account info, transaction details, or a log entry). |

A `logs` event's `data` is a single log entry:

```json
{
  "address": "klv1contract...",
  "caller": "klv1caller...",
  "contractId": 1,
  "status": "success",
  "resultCode": "Ok",
  "timestamp": 1234567890,
  "events": [
    {
      "address": "klv1contract...",
      "identifier": "transfer",
      "topics": ["746f706963", "..."],
      "data": ["646174", "..."],
      "order": 0,
      "isSystemLog": false
    }
  ]
}
```

`address`/`caller` are bech32-encoded; `topics`/`data` are hex-encoded byte strings, matching the shape already used for the Elasticsearch `logs` index. `caller`, `status` and `resultCode` mirror the producing transaction's sender/status/result code; they're omitted when the log's transaction hash isn't found in the block's transaction map. `status`/`resultCode` let a subscriber tell a log produced by a reverted/failed transaction apart from one whose effects actually committed — a transaction can still emit logs on its error path. `isSystemLog` marks an event generated by the node itself (e.g. an internal VM error) rather than by contract code, so a subscriber can filter node-internal noise out of a live feed; it's omitted (defaults to `false`) for ordinary contract-emitted events. `contractId` is the log-producing contract's index within its transaction's `Contracts` list (`kappContext.ContractID()`) — almost always `0`, since most transactions carry exactly one contract — not a per-contract identifier; it was previously always `0` on the Elasticsearch side before this field was wired up, regardless of index.

If the node operator has configured a mirror endpoint (`postConnectionURL`), delivery there is best-effort: a sustained slow or unresponsive mirror sheds events (dropped, not queued indefinitely) rather than applying backpressure to block processing. LOGS events reach the mirror only when the operator also passes `--ws-conn-logs` (off by default; it needs `--ws-conn-url`), so the mirror's shared post queue is not loaded with one post per log entry unless asked for. With it on, the mirror receives one copy of each log entry (under the entry's own `address`), regardless of how many addresses the entry is relevant to for websocket subscribers.

**Upgrade note (Elasticsearch):** no manual mapping step is needed.

- **New cluster:** a node with `logs` in `enabledIndexes` creates `logs-000001` at start-up, with its mapping and the `logs` alias. It first tries to delete the legacy template named `logs` (`_template/logs`) that older builds stored, and only if its one index pattern is `logs-*`. If the node's user cannot read or delete templates, the template stays: delete it by hand.
- **Existing `logs` index:** the node leaves it as it is, and also tries to delete that legacy template, under the same conditions. If the user cannot read templates, this is only logged at debug level. Elasticsearch maps the new `status` and `resultCode` fields on the first write, in the same shape a new cluster gets. The same happens to any field added to `data.Logs` or `data.Event` later, while a new cluster only makes it searchable if `indexer/templates/logs.go` declares it.

String fields are `text` with a `.keyword` subfield on both, so use `.keyword` (for example `events.address.keyword`) for exact matches. `events` is an object, not `nested`. `timestamp` is a plain number of seconds.

If you created `logs` by hand with `keyword` fields and `nested` events, as an earlier version of this note described, the node keeps that index but queries on `.keyword` return nothing, and a transaction with more than 10,000 events cannot be indexed. Reindex it into an index with the mapping in `indexer/templates/logs.go`.

`contractId` now carries the real contract index instead of `0`.

---

## Request/Response Messaging

After the initial subscription handshake, you can send JSON requests at any time to query data or manage subscriptions dynamically. Every request must include an `id` field (a client-chosen correlation string) and a `method` field.

### Request Format

```json
{
  "id": "your-correlation-id",
  "method": "method_name",
  "params": { ... }
}
```

### Response Format

On success:
```json
{
  "id": "your-correlation-id",
  "data": { ... }
}
```

On error:
```json
{
  "id": "your-correlation-id",
  "error": "description of what went wrong"
}
```

When your request is valid JSON and includes an `id`, the `id` in the response matches the `id` from your request, allowing you to correlate responses when sending multiple concurrent requests. For parse errors where the incoming frame is not valid JSON, the server may return an error without an `id` because it cannot reliably extract it.

---

## Available Methods

### `get_transaction`

Retrieve a transaction by its hash.

**Request:**
```json
{
  "id": "1",
  "method": "get_transaction",
  "params": {
    "hash": "abc123def456...",
    "withResults": true
  }
}
```

| Param | Required | Description |
|---|---|---|
| `hash` | Yes | The transaction hash to look up. |
| `withResults` | No | Whether to include execution results. Defaults to `false`. |

**Response (success):**
```json
{
  "id": "1",
  "data": {
    "hash": "abc123def456...",
    "status": "onChain",
    ...
  }
}
```

---

### `get_block`

Retrieve a block by nonce or hash. Provide one of the two; if both are provided, nonce takes priority.

**Request by nonce:**
```json
{
  "id": "2",
  "method": "get_block",
  "params": {
    "nonce": 12345,
    "withTxs": true
  }
}
```

**Request by hash:**
```json
{
  "id": "3",
  "method": "get_block",
  "params": {
    "hash": "blockhash123...",
    "withTxs": false
  }
}
```

| Param | Required | Description |
|---|---|---|
| `nonce` | One of `nonce` or `hash` | The block nonce (height). |
| `hash` | One of `nonce` or `hash` | The block hash. |
| `withTxs` | No | Whether to include full transaction details in the block. Defaults to `false`. |

---

### `subscribe`

Dynamically add new subscriptions to the current connection without reconnecting. Subscriptions are additive: calling subscribe multiple times merges the new types and addresses with existing ones.

**Request:**
```json
{
  "id": "4",
  "method": "subscribe",
  "params": {
    "types": ["accounts", "blocks"],
    "addresses": ["klv1newaddress..."]
  }
}
```

| Param | Required | Description |
|---|---|---|
| `types` | Yes | List of event types to add (`blocks`, `transactions`, `accounts`, `user_transactions`, `logs`). |
| `addresses` | No | List of addresses to watch (required for `accounts`, `user_transactions` and `logs`). |

**Response (success):**
```json
{
  "id": "4",
  "data": "subscribed"
}
```

**Response (invalid type):**
```json
{
  "id": "4",
  "error": "invalid subscription type: bad_type"
}
```

---

### `unsubscribe`

Remove specific subscriptions from the current connection. Unsubscribe is granular: it only removes the specified types and addresses without affecting other active subscriptions.

**Request:**
```json
{
  "id": "5",
  "method": "unsubscribe",
  "params": {
    "types": ["accounts"],
    "addresses": ["klv1oldaddress..."]
  }
}
```

| Param | Required | Description |
|---|---|---|
| `types` | Yes | List of event types to remove. |
| `addresses` | No | List of addresses to stop watching (required for `accounts`, `user_transactions` and `logs`). |

For address-specific types (`accounts`, `user_transactions`, `logs`), only the specified type is unsubscribed. If an address still has another one of these types active, it remains subscribed for that type. The address entry is fully removed only once all three (`accounts`, `user_transactions`, `logs`) are unsubscribed.

**Response (success):**
```json
{
  "id": "5",
  "data": "unsubscribed"
}
```

---

## Error Handling

Errors can occur in two contexts:

**During initial handshake:** If you send an invalid subscription type in the initial `subscribed_types` message, the server returns an error and closes the connection immediately.

**During request/response messaging:** If a request fails (invalid params, unknown method, resource not found), the server returns an error response with the matching `id`. The connection stays open.

Common error responses:

| Error | Cause |
|---|---|
| `"invalid json: ..."` | The message could not be parsed as JSON. |
| `"unknown method: ..."` | The `method` field is not one of the supported methods. |
| `"missing required param: hash"` | A `get_transaction` request was sent without a `hash`. |
| `"must provide nonce or hash"` | A `get_block` request was sent without either `nonce` or `hash`. |
| `"invalid subscription type: ..."` | A `subscribe` or `unsubscribe` request included an unrecognized type. |
| `"query not supported: facade unavailable"` | The node does not support data queries over WebSocket (non-indexer node). |

---

## Connection Lifecycle

- The server sends periodic ping frames. The client does not need to send pings, but must respond to pings (most WebSocket libraries handle this automatically).
- To disconnect, close the WebSocket connection normally. The server cleans up all subscriptions for the client automatically.
- If the server detects a broken connection, it removes the client and all associated subscriptions.
