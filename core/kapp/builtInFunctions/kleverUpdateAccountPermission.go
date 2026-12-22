package builtInFunctions

import (
	"fmt"
	"sync"

	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/klever-io/klever-go/vmcommon"
)

type kleverUpdateAccountPermission struct {
	baseAlwaysActiveHandler
	kappController kapp.KAppController
	funcGasCost    uint64
	marshaller     vmcommon.Marshalizer
	keyPrefix      []byte
	mutExecution   sync.RWMutex
	forkController core.ForkController
}

// NewKleverUpdateAccountPermissionFunc returns the update account permission built-in function component
func NewKleverUpdateAccountPermissionFunc(
	funcGasCost uint64,
	marshaller vmcommon.Marshalizer,
	forkController core.ForkController,
	kappController kapp.KAppController,
) (*kleverUpdateAccountPermission, error) {
	if check.IfNil(marshaller) {
		return nil, ErrNilMarshalizer
	}
	if check.IfNil(forkController) {
		return nil, ErrNilEnableEpochsHandler
	}

	e := &kleverUpdateAccountPermission{
		funcGasCost:    funcGasCost,
		marshaller:     marshaller,
		keyPrefix:      []byte(""),
		forkController: forkController,
		kappController: kappController,
	}

	return e, nil
}

// SetNewGasConfig is called whenever gas cost is changed
func (e *kleverUpdateAccountPermission) SetNewGasConfig(gasCost *vmcommon.GasCost) {
	if gasCost == nil {
		return
	}

	e.mutExecution.Lock()
	e.funcGasCost = gasCost.BuiltInCost.UpdateAccountPermission
	e.mutExecution.Unlock()
}

// ProcessBuiltinFunction replaces an account's permissions with the ones a contract lists: the
// caller must be the account itself or one of its ed25519 signers that alone may update them.
//
// A signer is an address and a weight, with no algorithm. From PQSignaturesV1, on an account that
// stores post-quantum keys (KLC-3239):
//   - listing a stored key's id keeps the key and its algorithm;
//   - leaving a stored key out of every permission drops it;
//   - an update that lists no Owner is refused and changes nothing;
//   - a contract can't add a post-quantum key: an id the account doesn't store becomes an ed25519
//     signer, so a dropped key comes back only through a transaction that carries its bytes.
func (e *kleverUpdateAccountPermission) ProcessBuiltinFunction(vmInput *vmcommon.ContractCallInput) (*vmcommon.VMOutput, error) {
	e.mutExecution.RLock()
	defer e.mutExecution.RUnlock()

	err := checkBasicKDAArguments(vmInput)
	if err != nil {
		return nil, err
	}

	address := vmInput.NextArg()

	contract, err := e.getUpdateAccountPermissionContract(vmInput)
	if err != nil {
		return nil, err
	}

	gasRemaining, err := computeBuiltinGasRemaining(vmInput.GasProvided, e.funcGasCost, e.forkController)
	if err != nil {
		return nil, err
	}
	vmOutput := &vmcommon.VMOutput{GasRemaining: gasRemaining, ReturnCode: vmcommon.Ok}

	err = e.keepStoredKeyAlgorithms(address, contract)
	if err != nil {
		return nil, err
	}

	//Using Kapps
	resultCode, err := e.kappController.GetAccountsKApp().UpdatePermission(vmInput.CallerAddr, address, contract)
	if err != nil {
		log.Trace("UpdatePermission error", "resultCode", resultCode, "err", err.Error())
		return nil, err
	}

	if resultCode != transaction.Transaction_Ok {
		err = fmt.Errorf("UpdatePermission error: %s", resultCode.String())
		log.Trace("UpdatePermission error", "resultCode", resultCode, "err", err.Error())
		return nil, err
	}

	return vmOutput, nil
}

// keepStoredKeyAlgorithms gives each listed signer that is a post-quantum key the account stores
// that key's algorithm, which the arguments can't carry. Without it the key would be listed as
// ed25519 and the update refused. An ed25519 signer is left as it is.
func (e *kleverUpdateAccountPermission) keepStoredKeyAlgorithms(address []byte, contract *transaction.UpdateAccountPermissionContract) error {
	if !e.forkController.PQSignaturesV1() {
		return nil
	}

	account, err := e.kappController.GetAccountsKApp().GetAccountsCacher().GetExistingUser(address)
	if err != nil {
		return err
	}

	stored := make(map[string]uint32)
	for _, permission := range account.GetPermissions() {
		for _, signer := range permission.GetSigners() {
			if keyid.Algorithm(signer.GetAlgorithm()) != keyid.Ed25519 {
				stored[string(signer.GetAddress())] = signer.GetAlgorithm()
			}
		}
	}

	for _, permission := range contract.GetPermissions() {
		for _, signer := range permission.GetSigners() {
			if algorithm, ok := stored[string(signer.GetAddress())]; ok {
				signer.Algorithm = transaction.SignatureAlgorithm(algorithm) // #nosec G115 a registered algorithm id
			}
		}
	}

	return nil
}

// getUpdateAccountPermissionContract convert the arguments to an UpdateAccountPermissionContract
func (e *kleverUpdateAccountPermission) getUpdateAccountPermissionContract(vmInput *vmcommon.ContractCallInput) (*transaction.UpdateAccountPermissionContract, error) {
	if len(vmInput.Arguments) < core.MinLenArgumentsUpdateAccountPermission {
		return nil, ErrInvalidArguments
	}

	permissionsBytes := vmInput.NextArg()

	permissions, err := DecodeAccountPermissionData(permissionsBytes)
	if err != nil {
		return nil, ErrInvalidArguments
	}

	contract := &transaction.UpdateAccountPermissionContract{
		Permissions: permissions,
	}

	return contract, nil
}

// IsInterfaceNil returns true if underlying object in nil
func (e *kleverUpdateAccountPermission) IsInterfaceNil() bool {
	return e == nil
}
