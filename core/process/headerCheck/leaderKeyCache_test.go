package headerCheck_test

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	cMock "github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core/process/headerCheck"
	"github.com/klever-io/klever-go/crypto"
	cryptoMock "github.com/klever-io/klever-go/crypto/mock"
	"github.com/klever-io/klever-go/crypto/signing"
	"github.com/klever-io/klever-go/crypto/signing/mcl"
	"github.com/klever-io/klever-go/crypto/signing/mcl/singlesig"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/sharding"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// coordinatorLedBy has the validator at the header's slot lead it
func coordinatorLedBy(keys ...[]byte) *cMock.NodesCoordinatorMock {
	return &cMock.NodesCoordinatorMock{
		ComputeValidatorsGroupCalled: func(_ []byte, slot uint64, _ uint32) ([]sharding.Validator, error) {
			key := keys[slot]
			v, err := sharding.NewValidator(key, key, 1, defaultChancesSelection)
			return []sharding.Validator{v}, err
		},
	}
}

func headerAtSlot(slot uint64) *block.Block {
	return &block.Block{Header: &block.BlockHeader{Slot: slot}}
}

func TestHeaderSigVerifier_DecodesEachLeaderKeyOnce(t *testing.T) {
	t.Parallel()

	keys := [][]byte{[]byte("aaa00000000000000000000000000000"), []byte("bbb00000000000000000000000000000")}
	decoded := make(map[string]int)
	verifiedWith := make([]string, 0)

	args := createHeaderSigVerifierArgs()
	args.NodesCoordinator = coordinatorLedBy(keys...)
	args.KeyGen = &cryptoMock.SingleSignKeyGenMock{
		PublicKeyFromByteArrayCalled: func(b []byte) (crypto.PublicKey, error) {
			decoded[string(b)]++
			return &cryptoMock.SingleSignPublicKey{
				ToByteArrayCalled: func() ([]byte, error) { return b, nil },
			}, nil
		},
	}
	args.SingleSigVerifier = &cryptoMock.SignerMock{
		VerifyStub: func(public crypto.PublicKey, _ []byte, _ []byte) error {
			key, err := public.ToByteArray()
			verifiedWith = append(verifiedWith, string(key))
			return err
		},
	}
	verifier, err := headerCheck.NewHeaderSigVerifier(args)
	require.NoError(t, err)

	for _, slot := range []uint64{0, 1, 0, 1} {
		require.NoError(t, verifier.VerifyRandSeed(headerAtSlot(slot)))
	}

	a, b := string(keys[0]), string(keys[1])
	assert.Equal(t, []string{a, b, a, b}, verifiedWith, "each header is checked with its own leader's key")
	assert.Equal(t, map[string]int{a: 1, b: 1}, decoded)
}

func TestHeaderSigVerifier_DoesNotKeepAKeyThatFailedToDecode(t *testing.T) {
	t.Parallel()

	errDecode := errors.New("decode failed")
	calls := 0
	args := createHeaderSigVerifierArgs()
	args.NodesCoordinator = coordinatorLedBy([]byte("aaa00000000000000000000000000000"))
	args.SingleSigVerifier = &cryptoMock.SignerMock{
		VerifyStub: func(crypto.PublicKey, []byte, []byte) error { return nil },
	}
	args.KeyGen = &cryptoMock.SingleSignKeyGenMock{
		PublicKeyFromByteArrayCalled: func([]byte) (crypto.PublicKey, error) {
			calls++
			if calls == 1 {
				return nil, errDecode
			}
			return &cryptoMock.SingleSignPublicKey{}, nil
		},
	}
	verifier, err := headerCheck.NewHeaderSigVerifier(args)
	require.NoError(t, err)

	require.ErrorIs(t, verifier.VerifyRandSeed(headerAtSlot(0)), errDecode)
	require.NoError(t, verifier.VerifyRandSeed(headerAtSlot(0)))
	assert.Equal(t, 2, calls)
}

// A cached key is shared by every goroutine that verifies a header of the same leader.
func TestHeaderSigVerifier_SharesACachedBLSKeyBetweenGoroutines(t *testing.T) {
	t.Parallel()

	keyGen := signing.NewKeyGenerator(mcl.NewSuiteBLS12())
	signer := &singlesig.BlsSingleSigner{}
	privateKey, publicKey := keyGen.GeneratePair()
	keyBytes, err := publicKey.ToByteArray()
	require.NoError(t, err)

	prevRandSeed := []byte("previous rand seed")
	randSeed, err := signer.Sign(privateKey, prevRandSeed)
	require.NoError(t, err)

	args := createHeaderSigVerifierArgs()
	args.NodesCoordinator = coordinatorLedBy(keyBytes)
	args.KeyGen = keyGen
	args.SingleSigVerifier = signer
	verifier, err := headerCheck.NewHeaderSigVerifier(args)
	require.NoError(t, err)

	good := &block.Block{Header: &block.BlockHeader{PrevRandSeed: prevRandSeed, RandSeed: randSeed}}
	forged := &block.Block{Header: &block.BlockHeader{PrevRandSeed: []byte("another seed"), RandSeed: randSeed}}

	var wg sync.WaitGroup
	var wrong atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				if verifier.VerifyRandSeed(good) != nil || verifier.VerifyRandSeed(forged) == nil {
					wrong.Add(1)
				}
			}
		}()
	}
	wg.Wait()

	assert.Zero(t, wrong.Load())
}
