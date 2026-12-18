package main

import (
	"crypto/mldsa"
	"crypto/rand"
	"errors"
)

var (
	errRejected = errors.New("valid signature rejected")
	errAccepted = errors.New("corrupted signature accepted")
)

// crossCheck is one interoperability check between two implementations.
type crossCheck struct {
	Name  string `json:"name"`
	Ok    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func runCrossCheck(name string, check func() error) crossCheck {
	if err := check(); err != nil {
		return crossCheck{Name: name, Error: err.Error()}
	}

	return crossCheck{Name: name, Ok: true}
}

// expectAgreement wants the valid signature accepted and the corrupted one
// rejected.
func expectAgreement(validOk, corruptedOk bool) error {
	if !validOk {
		return errRejected
	}
	if corruptedOk {
		return errAccepted
	}

	return nil
}

func mldsaVerifyBytes(pub, msg, sig []byte) bool {
	pk, err := mldsa.NewPublicKey(mldsa.MLDSA44(), pub)
	if err != nil {
		return false
	}

	return mldsa.Verify(pk, msg, sig, &mldsa.Options{Context: txContext}) == nil
}

func mldsaSignFresh(msg []byte) (pub, sig []byte, err error) {
	sk, err := mldsa.GenerateKey(mldsa.MLDSA44())
	if err != nil {
		return nil, nil, err
	}
	sig, err = sk.Sign(rand.Reader, msg, &mldsa.Options{Context: txContext})
	if err != nil {
		return nil, nil, err
	}

	return sk.PublicKey().Bytes(), sig, nil
}
