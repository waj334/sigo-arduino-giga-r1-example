package main

import (
	_ "embed"
	"fmt"

	"github.com/waj334/sigo-arduino-giga-r1-example/provision"
	"pkg.si-go.dev/chip/core/hal/hash"
)

// This identity CA is separate from assets/roots.pem, the HTTPS trust bundle.
// Its private key is never an embedded asset.
//
//go:embed assets/root-ca.pem
var tokenRootCAPEM []byte

//go:embed assets/root-ca-info.txt
var tokenRootCAInfo []byte

func reportTokenRootCA() {
	fmt.Println("DEVICE IDENTITY ROOT CA (validated on build host)")
	fmt.Printf("%s", string(tokenRootCAInfo))
	sum := hash.Sum256(tokenRootCAPEM)
	fmt.Printf("Embedded public CA: %d bytes; PEM SHA256=%s\n", len(tokenRootCAPEM), provision.Hex(sum[:]))
	fmt.Println("Token signatures use the device key; the CA certifies its public key.")
}
