package indexer

import (
	"encoding/hex"
	"math"
	"strconv"
	"strings"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/indexer/data"
)

// AlgorithmName names a signature algorithm id as the transaction proto does, without its "Sig"
// prefix: "Ed25519", "MLDSA44". An id the proto doesn't know is shown as its number.
func AlgorithmName(algorithm uint32) string {
	// the proto enum is int32: a larger id, such as a negative one read as uint32, has no name
	if algorithm > math.MaxInt32 {
		return strconv.FormatUint(uint64(algorithm), 10)
	}
	return strings.TrimPrefix(transaction.SignatureAlgorithm(algorithm).String(), "Sig") // #nosec G115
}

// signerIdentity shows a permission signer (KLC-3131). An ed25519 signer's address is its public
// key, shown as the account address it is, with no other field, as before. Any other signer's
// address is a key id: shown as encoding it as an account address would name an account that
// doesn't exist, so it is shown as a key id, with its algorithm, and the address stays empty.
func signerIdentity(converter core.PubkeyConverter, address []byte, algorithm uint32) (string, *data.SignerAlgorithm) {
	if algorithm == uint32(transaction.SignatureAlgorithm_SigEd25519) {
		return converter.Encode(address), nil
	}
	return "", &data.SignerAlgorithm{
		Algorithm:     algorithm,
		AlgorithmName: AlgorithmName(algorithm),
		KeyID:         hex.EncodeToString(address),
	}
}

// ConvertSignatureEnvelope shows a transaction's signature envelope (field 9), one entry for each
// signer, with its algorithm, key id and signature (KLC-3131). Nil when the transaction has none.
func ConvertSignatureEnvelope(signatures []*transaction.TxSignature) []data.TxSignature {
	if len(signatures) == 0 {
		return nil
	}
	converted := make([]data.TxSignature, 0, len(signatures))
	for _, s := range signatures {
		if s == nil {
			continue
		}
		algorithm := uint32(s.GetAlgorithm()) // #nosec G115
		converted = append(converted, data.TxSignature{
			Algorithm:     algorithm,
			AlgorithmName: AlgorithmName(algorithm),
			KeyID:         hex.EncodeToString(s.GetKeyId()),
			Signature:     hex.EncodeToString(s.GetSignature()),
			PublicKey:     hex.EncodeToString(s.GetPublicKey()),
		})
	}
	return converted
}
