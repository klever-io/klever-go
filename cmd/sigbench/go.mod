// Command sigbench is a standalone harness: its own module, so the node's
// go.mod keeps neither its Go 1.27 requirement nor go-fn-dsa, which promises
// no compatibility before 1.0.
module github.com/klever-io/klever-go/cmd/sigbench

go 1.27.5

require (
	// falcon.round3/fndsa is go-fn-dsa v0.2.0, whose hash id 0xFFFFFFFF is the
	// original (round-3) Falcon mode. v0.3.0 replaced that mode, so both
	// versions are linked side by side under two module paths.
	falcon.round3/fndsa v0.0.0
	github.com/cloudflare/circl v1.6.5
	github.com/klever-io/klever-go v0.0.0
	github.com/pornin/go-fn-dsa v0.3.0
	google.golang.org/protobuf v1.36.11
)

require (
	github.com/klever-io/klever-go-logger v1.3.1 // indirect
	github.com/mr-tron/base58 v1.3.0 // indirect
	github.com/multiformats/go-base36 v0.2.0 // indirect
	golang.org/x/crypto v0.54.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
)

replace (
	falcon.round3/fndsa v0.0.0 => github.com/pornin/go-fn-dsa v0.2.0
	github.com/klever-io/klever-go v0.0.0 => ../..
)
