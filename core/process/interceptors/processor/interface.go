package processor

import (
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/transaction"
)

// InterceptedTransactionHandler defines an intercepted data wrapper over transaction handler that has
// receiver and sender shard getters
type InterceptedTransactionHandler interface {
	SenderAddress() []byte
	Nonce() uint64
	Fee() int64
	KDAFee() data.KDAFeeHandler
	Transaction() data.TransactionHandler
	PermissionID() int32
	ValidatePermissionOperation([]byte) error
	Signature() [][]byte
	SignatureEnvelope() []*transaction.TxSignature
	FeeTransaction() *transaction.Transaction
}

// TXDataPool is a perspective of the data pool
type TXDataPool interface {
	AddData(key []byte, data interface{}, sizeInBytes int, cacheID string)
	Notify(txHash []byte, value interface{}, sizeInBytes int)
	SearchFirstData(key []byte) (value interface{}, ok bool)
}
