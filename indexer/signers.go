package indexer

import (
	"encoding/hex"
	"math"
	"strconv"
	"strings"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/process"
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

// permissionSigner shows a signer of an UpdateAccountPermission (KLC-3131). Before PQSignaturesV1
// the chain ignores a signer's algorithm and public key and stores it as ed25519, so pqSigners
// false shows every signer as ed25519, as it is on chain; that is the gate at the transaction's
// block epoch, so re-indexing history shows it as it was. A public key is shown only for a signer
// that isn't ed25519: the chain never registers one for an ed25519 signer.
func permissionSigner(converter core.PubkeyConverter, signer *transaction.AccKey, pqSigners bool) data.AccKey {
	algorithm := uint32(transaction.SignatureAlgorithm_SigEd25519)
	if pqSigners {
		algorithm = uint32(signer.GetAlgorithm()) // #nosec G115
	}
	address, signerAlgorithm := signerIdentity(converter, signer.GetAddress(), algorithm)
	shown := data.AccKey{Address: address, Weight: signer.GetWeight(), SignerAlgorithm: signerAlgorithm}
	if signerAlgorithm != nil {
		shown.PublicKey = hex.EncodeToString(signer.GetPublicKey())
	}
	return shown
}

// addReceiptSigners adds a SignedBy receipt's signers to its map. signer and weight are the last
// signer's, kept for clients that read them; signer is empty when that signer is not ed25519.
// A receipt that can't be read keeps signer and weight as its last pair of items, without signers.
func addReceiptSigners(converter core.PubkeyConverter, m map[string]interface{}, signedBy [][]byte) {
	signers, err := receiptSigners(converter, signedBy)
	if err != nil {
		log.Warn("SignedBy receipt indexed without its signers list", "error", err.Error())
		if last := len(signedBy)/2*2 - 2; last >= 0 {
			m["signer"] = converter.Encode(signedBy[last])
			m["weight"] = string(signedBy[last+1])
		}
		return
	}

	m["signers"] = signers
	if len(signers) > 0 {
		last := signers[len(signers)-1]
		m["signer"] = last.Address
		m["weight"] = strconv.FormatInt(last.Weight, 10)
	}
}

// receiptSigners shows every signer of a SignedBy receipt, each named as a permission signer is
// (KLC-3237). The receipt carries the algorithms itself, so it needs no fork gate.
func receiptSigners(converter core.PubkeyConverter, signedBy [][]byte) ([]data.ReceiptSigner, error) {
	signers, err := process.ParseSignedBy(signedBy)
	if err != nil {
		return nil, err
	}
	shown := make([]data.ReceiptSigner, 0, len(signers))
	for _, signer := range signers {
		address, algorithm := signerIdentity(converter, signer.Address, signer.Algorithm)
		shown = append(shown, data.ReceiptSigner{Address: address, Weight: signer.Weight, SignerAlgorithm: algorithm})
	}
	return shown, nil
}

// TransactionSignatures shows both signature fields of a transaction as sent: the legacy one
// (field 2), each signature hex encoded, and the envelope (field 9). Decode and the indexer both
// build them here, so the two can't drift apart. Each is nil when the transaction has none.
func TransactionSignatures(converter core.PubkeyConverter, tx *transaction.Transaction) ([]string, []data.TxSignature) {
	var legacy []string
	if len(tx.GetSignature()) > 0 {
		legacy = make([]string, 0, len(tx.GetSignature()))
		for _, signature := range tx.GetSignature() {
			legacy = append(legacy, hex.EncodeToString(signature))
		}
	}
	return legacy, convertSignatureEnvelope(converter, tx.GetSignatures())
}

// convertSignatureEnvelope shows a transaction's signature envelope (field 9), one entry for each
// signer (KLC-3131). Each signer is named as a permission signer is: an ed25519 signer by its
// address, any other by its algorithm and key id, so a client matches who signed against the
// permission's signers directly. The envelope is refused before PQSignaturesV1, so it needs no gate.
func convertSignatureEnvelope(converter core.PubkeyConverter, signatures []*transaction.TxSignature) []data.TxSignature {
	if len(signatures) == 0 {
		return nil
	}
	converted := make([]data.TxSignature, 0, len(signatures))
	for _, s := range signatures {
		if s == nil {
			continue
		}
		address, algorithm := envelopeSignerIdentity(converter, s)
		converted = append(converted, data.TxSignature{
			Address:         address,
			SignerAlgorithm: algorithm,
			Signature:       hex.EncodeToString(s.GetSignature()),
			PublicKey:       hex.EncodeToString(s.GetPublicKey()),
		})
	}
	return converted
}

// envelopeSignerIdentity names an envelope signer as signerIdentity does. An ed25519 key id that
// isn't an address's size names no account, so decode, which shows a transaction before any check,
// shows it by its key id rather than as an empty address; a block never carries one.
func envelopeSignerIdentity(converter core.PubkeyConverter, signature *transaction.TxSignature) (string, *data.SignerAlgorithm) {
	algorithm := uint32(signature.GetAlgorithm()) // #nosec G115
	if algorithm == uint32(transaction.SignatureAlgorithm_SigEd25519) && len(signature.GetKeyId()) != converter.Len() {
		return "", &data.SignerAlgorithm{
			Algorithm:     algorithm,
			AlgorithmName: AlgorithmName(algorithm),
			KeyID:         hex.EncodeToString(signature.GetKeyId()),
		}
	}
	return signerIdentity(converter, signature.GetKeyId(), algorithm)
}
