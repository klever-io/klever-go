package builtInFunctions

import (
	"bytes"
	"errors"
	"testing"

	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/kvm/mock/stub"
	"github.com/klever-io/klever-go/vmcommon"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newKAppControllerMock() *stub.KAppControllerStub {
	return &stub.KAppControllerStub{}
}

func TestNewKleverUpdateAccountPermissionFunc(t *testing.T) {
	forkController := mock.NewForkControllerStub()
	kappController := newKAppControllerMock()
	t.Run("NilMarshalizer", func(t *testing.T) {
		kuap, err := NewKleverUpdateAccountPermissionFunc(0, nil, forkController, kappController)
		assert.Nil(t, kuap)
		assert.Equal(t, ErrNilMarshalizer, err)
	})

	t.Run("NilForkController", func(t *testing.T) {
		kuap, err := NewKleverUpdateAccountPermissionFunc(0, &mock.MarshalizerMock{}, nil, kappController)
		assert.Nil(t, kuap)
		assert.Equal(t, ErrNilEnableEpochsHandler, err)
	})

	t.Run("ValidInput", func(t *testing.T) {
		kuap, err := NewKleverUpdateAccountPermissionFunc(0, &mock.MarshalizerMock{}, forkController, kappController)
		assert.NotNil(t, kuap)
		assert.Nil(t, err)
	})
}

// cacherOf serves one account, with these permissions, for every address
func cacherOf(permissions []*state.Permission) func() state.AccountsCacher {
	account := &mock.UserAccountHandlerStub{GetPermissionsCalled: func() []*state.Permission { return permissions }}
	return func() state.AccountsCacher {
		return &mock.AccountsCacherStub{
			GetExistingUserCalled: func([]byte) (state.UserAccountHandler, error) { return account, nil },
		}
	}
}

func createMock() *kleverUpdateAccountPermission {
	forkController := mock.NewForkControllerStub()
	kappController := newKAppControllerMock()

	kuap, _ := NewKleverUpdateAccountPermissionFunc(100, &mock.MarshalizerMock{}, forkController, kappController)
	return kuap

}

func TestSetNewGasConfig(t *testing.T) {
	kuap := createMock()

	t.Run("NilGasCost", func(t *testing.T) {
		initialGasCost := kuap.funcGasCost
		kuap.SetNewGasConfig(nil)
		assert.Equal(t, initialGasCost, kuap.funcGasCost)
	})

	t.Run("ValidGasCost", func(t *testing.T) {
		newGasCost := &vmcommon.GasCost{
			BuiltInCost: vmcommon.BuiltInCost{
				UpdateAccountPermission: 200,
			},
		}
		kuap.SetNewGasConfig(newGasCost)
		assert.Equal(t, uint64(200), kuap.funcGasCost)
	})
}

func makeAddress(addr string) []byte {
	data := make([]byte, 32)
	copy(data, addr)
	return data
}

func TestProcessBuiltinFunction(t *testing.T) {
	defaultAddress := makeAddress("address")
	recipientAddress := makeAddress("recipient")

	testPermission, err := EncodeAccountPermissionData([]*transaction.AccPermission{
		{
			Signers:    []*transaction.AccKey{{Address: recipientAddress, Weight: 1}},
			Threshold:  1,
			Operations: transaction.EncodeContractPermissions(transaction.TXContract_UpdateAccountPermissionContractType),
		},
	})
	require.NoError(t, err)

	t.Run("NilVMInput", func(t *testing.T) {
		kuap := createMock()

		var vmInput *vmcommon.ContractCallInput = nil
		vmOutput, err := kuap.ProcessBuiltinFunction(vmInput)
		assert.Nil(t, vmOutput)
		assert.Equal(t, ErrNilVmInput, err)
	})

	t.Run("InvalidArguments", func(t *testing.T) {
		kuap := createMock()

		vmInput := &vmcommon.ContractCallInput{
			VMInput: vmcommon.VMInput{
				Arguments: [][]byte{defaultAddress},
			},
		}
		vmOutput, err := kuap.ProcessBuiltinFunction(vmInput)
		assert.Nil(t, vmOutput)
		assert.Equal(t, ErrInvalidArguments, err)
	})

	t.Run("InvalidPermission", func(t *testing.T) {
		kuap := createMock()

		vmInput := &vmcommon.ContractCallInput{
			VMInput: vmcommon.VMInput{
				Arguments: [][]byte{defaultAddress, []byte("permissions")},
			},
			RecipientAddr: recipientAddress,
		}

		vmOutput, err := kuap.ProcessBuiltinFunction(vmInput)
		assert.Nil(t, vmOutput)
		assert.Equal(t, ErrInvalidArguments, err)
	})

	t.Run("UpdatePermissionError", func(t *testing.T) {
		kuap := createMock()
		kuap.kappController.(*stub.KAppControllerStub).GetAccountsKAppCalled = func() kapp.AccountsKapp {
			return &stub.KAppAccountsStub{
				GetAccountsCacherCalled: cacherOf(nil),
				UpdatePermissionCalled: func(authorizer []byte, target []byte, contract *transaction.UpdateAccountPermissionContract) (transaction.Transaction_TXResultCode, error) {
					return transaction.Transaction_AccountError, errors.New("update error")
				},
			}
		}

		vmInput := &vmcommon.ContractCallInput{
			VMInput: vmcommon.VMInput{
				Arguments:   [][]byte{defaultAddress, testPermission}, // Valid encoded empty permission
				GasProvided: 100,
			},
			RecipientAddr: recipientAddress,
		}

		vmOutput, err := kuap.ProcessBuiltinFunction(vmInput)
		assert.Nil(t, vmOutput)
		assert.EqualError(t, err, "update error")
	})

	t.Run("UpdatePermissionInvalidResultCode", func(t *testing.T) {
		kuap := createMock()
		kuap.kappController.(*stub.KAppControllerStub).GetAccountsKAppCalled = func() kapp.AccountsKapp {
			return &stub.KAppAccountsStub{
				GetAccountsCacherCalled: cacherOf(nil),
				UpdatePermissionCalled: func(authorizer []byte, target []byte, contract *transaction.UpdateAccountPermissionContract) (transaction.Transaction_TXResultCode, error) {
					return transaction.Transaction_AccountError, nil
				},
			}
		}

		vmInput := &vmcommon.ContractCallInput{
			VMInput: vmcommon.VMInput{
				Arguments:   [][]byte{defaultAddress, testPermission}, // Valid encoded empty permission
				GasProvided: 100,
			},
			RecipientAddr: recipientAddress,
		}

		vmOutput, err := kuap.ProcessBuiltinFunction(vmInput)
		assert.Nil(t, vmOutput)
		assert.EqualError(t, err, "UpdatePermission error: AccountError")
	})

	t.Run("SuccessfulUpdate", func(t *testing.T) {
		kuap := createMock()
		kuap.kappController.(*stub.KAppControllerStub).GetAccountsKAppCalled = func() kapp.AccountsKapp {
			return &stub.KAppAccountsStub{GetAccountsCacherCalled: cacherOf(nil)}
		}

		vmInput := &vmcommon.ContractCallInput{
			VMInput: vmcommon.VMInput{
				Arguments:   [][]byte{defaultAddress, testPermission}, // Valid encoded empty permission
				GasProvided: 200,
			},
			RecipientAddr: recipientAddress,
		}

		vmOutput, err := kuap.ProcessBuiltinFunction(vmInput)
		assert.NotNil(t, vmOutput)
		assert.Nil(t, err)
		assert.Equal(t, uint64(0x64), vmOutput.GasRemaining)
		assert.Equal(t, vmcommon.Ok, vmOutput.ReturnCode)
	})

	t.Run("AuthorizesAgainstCallerAddrNotRecipientAddr", func(t *testing.T) {
		kuap := createMock()

		callerAddress := makeAddress("caller")
		var capturedAuthorizer []byte
		kuap.kappController.(*stub.KAppControllerStub).GetAccountsKAppCalled = func() kapp.AccountsKapp {
			return &stub.KAppAccountsStub{
				GetAccountsCacherCalled: cacherOf(nil),
				UpdatePermissionCalled: func(authorizer []byte, target []byte, contract *transaction.UpdateAccountPermissionContract) (transaction.Transaction_TXResultCode, error) {
					capturedAuthorizer = authorizer
					return transaction.Transaction_Ok, nil
				},
			}
		}

		vmInput := &vmcommon.ContractCallInput{
			VMInput: vmcommon.VMInput{
				CallerAddr:  callerAddress,
				Arguments:   [][]byte{defaultAddress, testPermission},
				GasProvided: 200,
			},
			RecipientAddr: recipientAddress,
		}

		vmOutput, err := kuap.ProcessBuiltinFunction(vmInput)
		require.NoError(t, err)
		require.NotNil(t, vmOutput)
		assert.Equal(t, callerAddress, capturedAuthorizer)
		assert.NotEqual(t, recipientAddress, capturedAuthorizer)
	})
}

func TestGetUpdateAccountPermissionContract(t *testing.T) {
	defaultAddress := makeAddress("address")

	kuap := createMock()

	t.Run("InsufficientArguments", func(t *testing.T) {
		vmInput := &vmcommon.ContractCallInput{
			VMInput: vmcommon.VMInput{
				Arguments: [][]byte{},
			},
		}
		contract, err := kuap.getUpdateAccountPermissionContract(vmInput)
		assert.Nil(t, contract)
		assert.Equal(t, ErrInvalidArguments, err)
	})

	t.Run("EmptyPermissionArguments", func(t *testing.T) {
		vmInput := &vmcommon.ContractCallInput{
			VMInput: vmcommon.VMInput{
				Arguments: [][]byte{defaultAddress},
			},
		}
		address := vmInput.NextArg()
		assert.Equal(t, defaultAddress, address.Bytes())
		contract, err := kuap.getUpdateAccountPermissionContract(vmInput)
		assert.Nil(t, contract)
		assert.Equal(t, ErrInvalidArguments, err)
	})

	t.Run("InvalidPermissionsEncoding", func(t *testing.T) {
		vmInput := &vmcommon.ContractCallInput{
			VMInput: vmcommon.VMInput{
				Arguments: [][]byte{defaultAddress, []byte("invalid")},
			},
		}
		address := vmInput.NextArg()
		assert.Equal(t, defaultAddress, address.Bytes())
		contract, err := kuap.getUpdateAccountPermissionContract(vmInput)
		assert.Nil(t, contract)
		assert.Error(t, err)
	})

	t.Run("ValidInput", func(t *testing.T) {
		testPermission := []*transaction.AccPermission{
			{
				Signers:    []*transaction.AccKey{{Address: defaultAddress, Weight: 1}},
				Threshold:  1,
				Operations: transaction.EncodeContractPermissions(transaction.TXContract_UpdateAccountPermissionContractType),
			},
		}
		validPermissions, err := EncodeAccountPermissionData(testPermission)
		require.NoError(t, err)

		vmInput := &vmcommon.ContractCallInput{
			VMInput: vmcommon.VMInput{
				Arguments: [][]byte{defaultAddress, validPermissions},
			},
		}
		address := vmInput.NextArg()
		assert.Equal(t, defaultAddress, address.Bytes())
		contract, err := kuap.getUpdateAccountPermissionContract(vmInput)
		assert.NotNil(t, contract)
		assert.Nil(t, err)
		assert.Equal(t, testPermission, contract.Permissions)
	})
}

func TestIsInterfaceNil(t *testing.T) {
	t.Run("NilInterface", func(t *testing.T) {
		var kuap *kleverUpdateAccountPermission
		assert.True(t, kuap.IsInterfaceNil())
	})

	t.Run("NonNilInterface", func(t *testing.T) {
		forkController := mock.NewForkControllerStub()
		kappController := newKAppControllerMock()
		kuap, _ := NewKleverUpdateAccountPermissionFunc(100, &mock.MarshalizerMock{}, forkController, kappController)
		assert.False(t, kuap.IsInterfaceNil())
	})
}

// KLC-3239: the arguments carry no algorithm, so a stored post-quantum key keeps its own, in every
// permission that lists it, and any other signer stays ed25519
func TestProcessBuiltinFunction_AStoredKeyKeepsItsAlgorithm(t *testing.T) {
	t.Parallel()

	stored, unknown, wallet := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{3}, 32)
	permissions := []*state.Permission{
		{Signers: []*state.Key{{Address: wallet, Weight: 1}}},
		{Signers: []*state.Key{{Address: stored, Weight: 1, Algorithm: uint32(keyid.MLDSA44)}}},
	}
	encoded, err := EncodeAccountPermissionData([]*transaction.AccPermission{
		{Threshold: 1, Signers: []*transaction.AccKey{{Address: wallet, Weight: 1}, {Address: stored, Weight: 2}}},
		{Threshold: 1, Signers: []*transaction.AccKey{{Address: stored, Weight: 1}, {Address: unknown, Weight: 1}}},
	})
	require.NoError(t, err)

	const ed25519, mldsa44 = transaction.SignatureAlgorithm_SigEd25519, transaction.SignatureAlgorithm_SigMLDSA44
	for name, c := range map[string]struct {
		pqFork bool
		want   []transaction.SignatureAlgorithm
	}{
		"from the fork":   {true, []transaction.SignatureAlgorithm{ed25519, mldsa44, mldsa44, ed25519}},
		"before the fork": {false, []transaction.SignatureAlgorithm{ed25519, ed25519, ed25519, ed25519}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var got []transaction.SignatureAlgorithm
			kappController := newKAppControllerMock()
			kappController.GetAccountsKAppCalled = func() kapp.AccountsKapp {
				return &stub.KAppAccountsStub{
					GetAccountsCacherCalled: cacherOf(permissions),
					UpdatePermissionCalled: func(_, _ []byte, contract *transaction.UpdateAccountPermissionContract) (transaction.Transaction_TXResultCode, error) {
						for _, permission := range contract.Permissions {
							for _, signer := range permission.Signers {
								got = append(got, signer.Algorithm)
							}
						}
						return transaction.Transaction_Ok, nil
					},
				}
			}
			kuap, err := NewKleverUpdateAccountPermissionFunc(100, &mock.MarshalizerMock{},
				mock.NewForkControllerStub().SetFork("PQSignaturesV1", c.pqFork), kappController)
			require.NoError(t, err)

			_, err = kuap.ProcessBuiltinFunction(&vmcommon.ContractCallInput{
				VMInput: vmcommon.VMInput{Arguments: [][]byte{wallet, encoded}, GasProvided: 200},
			})
			require.NoError(t, err)
			assert.Equal(t, c.want, got)
		})
	}
}

// An account that can't be loaded reaches UpdatePermission, which adds the receipt that says so
func TestProcessBuiltinFunction_LeavesAnAccountItCantLoadToUpdatePermission(t *testing.T) {
	t.Parallel()

	errUpdate := errors.New("reported by UpdatePermission")
	kuap := createMock()
	kuap.kappController.(*stub.KAppControllerStub).GetAccountsKAppCalled = func() kapp.AccountsKapp {
		return &stub.KAppAccountsStub{
			GetAccountsCacherCalled: func() state.AccountsCacher {
				return &mock.AccountsCacherStub{
					GetExistingUserCalled: func([]byte) (state.UserAccountHandler, error) { return nil, errors.New("load failed") },
				}
			},
			UpdatePermissionCalled: func(_, _ []byte, _ *transaction.UpdateAccountPermissionContract) (transaction.Transaction_TXResultCode, error) {
				return transaction.Transaction_LoadAccountError, errUpdate
			},
		}
	}
	encoded, err := EncodeAccountPermissionData(nil)
	require.NoError(t, err)

	_, err = kuap.ProcessBuiltinFunction(&vmcommon.ContractCallInput{
		VMInput: vmcommon.VMInput{Arguments: [][]byte{makeAddress("target"), encoded}, GasProvided: 200},
	})
	require.ErrorIs(t, err, errUpdate)
}
