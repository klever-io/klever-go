package signatureEnvelope

import (
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/integrationTest"
	"github.com/klever-io/klever-go/integrationTest/processorNode"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/stretchr/testify/require"
)

// transferAmount is what each transfer in the lifecycle moves
const transferAmount = 1000

// lifecycle is one account's chain of transactions across the test nodes
type lifecycle struct {
	t       *testing.T
	nodes   []*processorNode.ProcessorNode
	chain   *chain
	owner   *processorNode.NodeAccount
	payee   *processorNode.NodeAccount
	settled uint64 // the owner's committed nonce
}

// transfer builds the owner's next transfer and returns it with the hash its signers sign
func (l *lifecycle) transfer() (*transaction.Transaction, []byte) {
	return transferTx(l.t, l.nodes[0], l.owner, l.payee, transferAmount)
}

// attempt builds a transfer at the owner's next nonce without using that nonce up
func (l *lifecycle) attempt() (*transaction.Transaction, []byte) {
	tx, txHash := l.transfer()
	l.owner.Nonce--
	return tx, txHash
}

// commit checks that both admission sites accept the transactions, sends them, puts them in a
// block and checks every node ran them
func (l *lifecycle) commit(txs ...*transaction.Transaction) {
	l.t.Helper()
	for _, tx := range txs {
		interceptor, validator, err := l.nodes[0].AdmissionVerdicts(tx)
		require.NoError(l.t, err)
		require.NoError(l.t, interceptor, "the interceptor refused it")
		require.NoError(l.t, validator, "the tx validator refused it")
	}
	before := balance(l.nodes[0], l.payee)
	l.nodes = proposeOneBlock(l.t, l.nodes, l.chain, txs...)
	l.settled += uint64(len(txs))
	for _, n := range l.nodes {
		require.Equal(l.t, l.settled, nonce(n, l.owner))
		if txs[len(txs)-1].RawData.Contract[0].Type == transaction.TXContract_TransferContractType {
			require.Equal(l.t, before+transferAmount, balance(n, l.payee))
		}
	}
}

// site says which checks can see why a transaction is wrong
type site int

const (
	// anySite: the envelope's shape is wrong, which every site checks, the interceptor included
	anySite site = iota
	// stateSites: only the account's permission shows it, which the interceptor does not read;
	// the tx validator, against the committed state, and block processing refuse it
	stateSites
	// admissionOnly: only the tx validator refuses it, and only as a new transaction
	admissionOnly
)

// refuse checks that the three sites agree on a transaction: the tx validator refuses it with
// want, the interceptor too when it can see why and otherwise lets it through, and a block built
// with the transaction in every pool leaves it out on every node, unless only admission refuses it
func (l *lifecycle) refuse(tx *transaction.Transaction, want error, sites site) {
	l.t.Helper()
	interceptor, validator, err := l.nodes[0].AdmissionVerdicts(tx)
	require.NoError(l.t, err)
	require.ErrorIs(l.t, validator, want, "tx validator")
	if sites == anySite {
		require.ErrorIs(l.t, interceptor, want, "interceptor")
	} else {
		require.NoError(l.t, interceptor, "the interceptor reads no permission")
	}
	_, err = l.nodes[0].SendTransaction(tx)
	require.ErrorIs(l.t, err, want, "admission")
	if sites == admissionOnly {
		return
	}

	if l.chain.slot%slotsPerEpoch == 0 { // an epoch start block carries no transactions
		l.nodes = proposeOneBlock(l.t, l.nodes, l.chain)
	}
	addToEveryPool(l.t, l.nodes, tx)
	l.nodes = proposeOneBlock(l.t, l.nodes, l.chain)
	for _, n := range l.nodes {
		require.False(l.t, n.Blkc.GetCurrentBlockHeader().GetIsEpochStart(), "block processing never saw the transaction")
		require.Equal(l.t, l.settled, nonce(n, l.owner), "block processing ran what admission refused")
	}
	l.dropFromPools(tx)
}

// dropFromPools takes a refused transaction out of every pool, so it does not wait there for a
// later block
func (l *lifecycle) dropFromPools(tx *transaction.Transaction) {
	l.t.Helper()
	key := poolKey(l.t, l.nodes[0], tx)
	for _, n := range l.nodes {
		n.DataPool.Transactions().RemoveData(key, "0")
		_, found := n.DataPool.Transactions().SearchFirstData(key)
		require.False(l.t, found, "the refused transaction is still in a pool")
	}
}

// epoch is the epoch of the last block every node committed
func (l *lifecycle) epoch() uint32 {
	l.t.Helper()
	epoch := headEpoch(l.nodes[0])
	for _, n := range l.nodes {
		require.Equal(l.t, epoch, headEpoch(n))
	}
	return epoch
}

func headEpoch(node *processorNode.ProcessorNode) uint32 {
	head := node.Blkc.GetCurrentBlockHeader()
	if check.IfNil(head) {
		head = node.Blkc.GetGenesisHeader()
	}
	return head.GetEpoch()
}

// slotsPerEpoch is the processor nodes' epoch length
const slotsPerEpoch = 6

// nextEpoch commits empty blocks until the chain is in the next epoch
func (l *lifecycle) nextEpoch() {
	l.t.Helper()
	next := l.epoch() + 1
	var err error
	for blocks := 0; l.epoch() < next; blocks++ {
		require.Less(l.t, blocks, 2*slotsPerEpoch, "the chain does not reach the next epoch")
		l.chain.slot, l.chain.nonce, l.nodes, err = integrationTest.ProposeAndSyncOneBlock(l.t, l.nodes, 0, l.chain.slot, l.chain.nonce)
		require.NoError(l.t, err)
	}
	require.Equal(l.t, next, l.epoch())
}

// envelopeOnly moves a transaction's signers into field 9
func envelopeOnly(tx *transaction.Transaction, entries ...*transaction.TxSignature) *transaction.Transaction {
	tx.Signature = nil
	tx.Signatures = entries
	return tx
}

// byID lists a stored ML-DSA-44 key in a permission by its key id, as a later update does
func (k mldsaKey) byID(weight int64) *transaction.AccKey {
	return &transaction.AccKey{Address: k.id, Weight: weight, Algorithm: transaction.SignatureAlgorithm_SigMLDSA44}
}

// tampered copies an envelope entry and changes it
func tampered(entry *transaction.TxSignature, change func(*transaction.TxSignature)) *transaction.TxSignature {
	changed := &transaction.TxSignature{
		Algorithm: entry.Algorithm,
		KeyId:     append([]byte(nil), entry.KeyId...),
		Signature: append([]byte(nil), entry.Signature...),
	}
	change(changed)
	return changed
}

// KLC-3132: one account goes from an ed25519 signer to hybrid signers to ML-DSA-44 signers only,
// across epochs, on every node. At each stage the transactions its permission allows pass the
// interceptor, the tx validator and block processing, and the three sites agree on the ones it
// does not allow.
func TestEnvelope_AnAccountMovesFromEd25519ToMLDSASignersAcrossEpochs(t *testing.T) {
	nodes, wallets := setupNodes(t)
	l := &lifecycle{t: t, nodes: nodes, chain: newChain(), owner: wallets[0], payee: wallets[1]}
	a, b := newMLDSAKey(t, 1), newMLDSAKey(t, 2)

	// legacy: the ed25519 key signs through field 2 and through a field-9 entry
	require.Zero(t, l.epoch())
	tx, _ := l.transfer()
	l.commit(tx)
	tx, _ = l.transfer()
	l.commit(envelopeOnly(tx, walletEntry(t, l.nodes[0], l.owner, tx)))

	// an ML-DSA key the account never registered signs nothing
	tx, txHash := l.attempt()
	l.refuse(envelopeOnly(tx, b.sign(t, txHash)), common.ErrInvalidSignature, stateSites)

	// hybrid: ed25519 + A, threshold 2
	register, _ := updatePermissionTx(t, l.nodes[0], l.owner, ownerPermission(2, walletSigner(l.owner), a.withProof(1)))
	l.commit(register)
	tx, txHash = l.transfer()
	l.commit(envelopeOnly(tx, walletEntry(t, l.nodes[0], l.owner, tx), a.sign(t, txHash)))
	l.refuseBelowThresholdAndMalformed(a)

	// in a later epoch (the refusals above take several blocks): ed25519 and A add B
	l.nextEpoch()
	update, _ := updatePermissionTx(t, l.nodes[0], l.owner, ownerPermission(2, walletSigner(l.owner), a.byID(1), b.withProof(1)))
	l.commit(envelopeOnly(update, walletEntry(t, l.nodes[0], l.owner, update), a.sign(t, hashOf(t, l.nodes[0], update))))
	tx, txHash = l.transfer()
	l.commit(envelopeOnly(tx, a.sign(t, txHash), b.sign(t, txHash)))

	// three signers where two meet the threshold: the surplus entry is refused in a new transaction
	tx, txHash = l.attempt()
	l.refuse(envelopeOnly(tx, walletEntry(t, l.nodes[0], l.owner, tx), a.sign(t, txHash), b.sign(t, txHash)),
		process.ErrSurplusSignatures, admissionOnly)

	// in a later epoch again: ed25519 and B drop A
	l.nextEpoch()
	update, _ = updatePermissionTx(t, l.nodes[0], l.owner, ownerPermission(2, walletSigner(l.owner), b.byID(1)))
	l.commit(envelopeOnly(update, walletEntry(t, l.nodes[0], l.owner, update), b.sign(t, hashOf(t, l.nodes[0], update))))
	for _, n := range l.nodes {
		require.Empty(t, storedPQKey(t, n, l.owner.Address, a.id), "the dropped key left the data trie")
		require.Equal(t, b.public, storedPQKey(t, n, l.owner.Address, b.id))
	}

	tx, txHash = l.attempt()
	l.refuse(envelopeOnly(tx, walletEntry(t, l.nodes[0], l.owner, tx), a.sign(t, txHash)), common.ErrInvalidSignature, stateSites)
	tx, txHash = l.transfer()
	l.commit(envelopeOnly(tx, walletEntry(t, l.nodes[0], l.owner, tx), b.sign(t, txHash)))

	// in a later epoch again: ed25519 and B leave B the only signer, so the account signs with
	// ML-DSA-44 alone and its ed25519 key no longer signs
	l.nextEpoch()
	update, _ = updatePermissionTx(t, l.nodes[0], l.owner, ownerPermission(1, b.byID(1)))
	l.commit(envelopeOnly(update, walletEntry(t, l.nodes[0], l.owner, update), b.sign(t, hashOf(t, l.nodes[0], update))))
	tx, txHash = l.transfer()
	l.commit(envelopeOnly(tx, b.sign(t, txHash)))
	tx, _ = l.attempt()
	l.refuse(tx, common.ErrInvalidSignature, stateSites)
}

// refuseBelowThresholdAndMalformed sends what a hybrid ed25519 + key, threshold 2, account must
// refuse
func (l *lifecycle) refuseBelowThresholdAndMalformed(key mldsaKey) {
	t := l.t
	t.Helper()
	cases := []struct {
		name  string
		want  error
		sites site
		build func(tx *transaction.Transaction, txHash []byte) *transaction.Transaction
	}{
		{"the ML-DSA key alone", common.ErrSignatureThreshold, stateSites, func(tx *transaction.Transaction, txHash []byte) *transaction.Transaction {
			return envelopeOnly(tx, key.sign(t, txHash))
		}},
		{"the ed25519 key alone through field 2", common.ErrSignatureThreshold, stateSites, func(tx *transaction.Transaction, _ []byte) *transaction.Transaction {
			return tx
		}},
		// field 9 alone would pass, so only the rule against both fields refuses it
		{"field 2 and field 9 together", process.ErrMixedSignatureFields, anySite, func(tx *transaction.Transaction, txHash []byte) *transaction.Transaction {
			tx.Signatures = []*transaction.TxSignature{walletEntry(t, l.nodes[0], l.owner, tx), key.sign(t, txHash)}
			return tx
		}},
		{"an ML-DSA-65 entry", process.ErrSignatureAlgorithmNotEnabled, anySite, func(tx *transaction.Transaction, txHash []byte) *transaction.Transaction {
			entry := tampered(key.sign(t, txHash), func(e *transaction.TxSignature) { e.Algorithm = transaction.SignatureAlgorithm_SigMLDSA65 })
			return envelopeOnly(tx, walletEntry(t, l.nodes[0], l.owner, tx), entry)
		}},
		{"a short signature", common.ErrInvalidSignatureLength, anySite, func(tx *transaction.Transaction, txHash []byte) *transaction.Transaction {
			entry := tampered(key.sign(t, txHash), func(e *transaction.TxSignature) { e.Signature = e.Signature[:len(e.Signature)-1] })
			return envelopeOnly(tx, walletEntry(t, l.nodes[0], l.owner, tx), entry)
		}},
		{"a corrupted signature", common.ErrInvalidSignature, stateSites, func(tx *transaction.Transaction, txHash []byte) *transaction.Transaction {
			entry := tampered(key.sign(t, txHash), func(e *transaction.TxSignature) { e.Signature[0] ^= 0xff })
			return envelopeOnly(tx, walletEntry(t, l.nodes[0], l.owner, tx), entry)
		}},
		{"the same key twice", common.ErrDupSignature, anySite, func(tx *transaction.Transaction, txHash []byte) *transaction.Transaction {
			return envelopeOnly(tx, walletEntry(t, l.nodes[0], l.owner, tx), key.sign(t, txHash), key.sign(t, txHash))
		}},
	}
	for _, c := range cases {
		tx, txHash := l.attempt()
		t.Log(c.name)
		l.refuse(c.build(tx, txHash), c.want, c.sites)
	}
}
