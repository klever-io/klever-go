package process

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/data/state"
)

// ErrInvalidSignedBy signals a SignedBy receipt whose signers can't be read
var ErrInvalidSignedBy = errors.New("invalid SignedBy receipt")

// SignedBySigner is one signer of a SignedBy receipt
type SignedBySigner struct {
	// Address is an ed25519 signer's address; any other signer's key id
	Address   []byte
	Weight    int64
	Algorithm uint32
}

// appendSignedBy adds a signer to a SignedBy receipt's data: its address and its weight, then its
// algorithm id unless that is ed25519. So a receipt with ed25519 signers only keeps the form it had
// before PQSignaturesV1. The weight and the algorithm are decimal text. Receipts are stored with
// the transaction, so changing this form needs a fork.
func appendSignedBy(signedBy [][]byte, signer *state.Key) [][]byte {
	signedBy = append(signedBy, signer.Address, []byte(strconv.FormatInt(signer.Weight, 10)))
	if keyid.Algorithm(signer.Algorithm) == keyid.Ed25519 {
		return signedBy
	}
	return append(signedBy, []byte(strconv.FormatUint(uint64(signer.Algorithm), 10)))
}

// ParseSignedBy reads the signers appendSignedBy wrote. An item of an address's size starts the
// next signer; an algorithm id is always shorter. Only the exact form appendSignedBy writes is read:
// a number spelled another way, such as "+1" or "01", or an explicit ed25519 algorithm, is an error.
func ParseSignedBy(signedBy [][]byte) ([]SignedBySigner, error) {
	signers := make([]SignedBySigner, 0, len(signedBy)/2)
	for i := 0; i < len(signedBy); {
		if len(signedBy[i]) != keyid.Size || i+1 == len(signedBy) {
			return nil, fmt.Errorf("%w: item %d", ErrInvalidSignedBy, i)
		}
		weight, err := parseSignedByWeight(signedBy[i+1])
		if err != nil {
			return nil, err
		}
		signer := SignedBySigner{Address: signedBy[i], Weight: weight, Algorithm: uint32(keyid.Ed25519)}
		i += 2

		if i < len(signedBy) && len(signedBy[i]) != keyid.Size {
			signer.Algorithm, err = parseSignedByAlgorithm(signedBy[i])
			if err != nil {
				return nil, err
			}
			i++
		}
		signers = append(signers, signer)
	}
	return signers, nil
}

func parseSignedByWeight(item []byte) (int64, error) {
	weight, err := strconv.ParseInt(string(item), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: weight: %w", ErrInvalidSignedBy, err)
	}
	if strconv.FormatInt(weight, 10) != string(item) {
		return 0, fmt.Errorf("%w: weight %q", ErrInvalidSignedBy, item)
	}
	return weight, nil
}

func parseSignedByAlgorithm(item []byte) (uint32, error) {
	algorithm, err := strconv.ParseUint(string(item), 10, 32)
	if err != nil {
		return 0, fmt.Errorf("%w: algorithm: %w", ErrInvalidSignedBy, err)
	}
	if algorithm == uint64(keyid.Ed25519) || strconv.FormatUint(algorithm, 10) != string(item) {
		return 0, fmt.Errorf("%w: algorithm %q", ErrInvalidSignedBy, item)
	}
	return uint32(algorithm), nil
}
