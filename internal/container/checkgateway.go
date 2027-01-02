package container

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// checkGatewayPrefix starts the key of a check's own gateway. No run id does.
const checkGatewayPrefix = "check_"

// CheckGatewayKey is the key of the gateway of the check that runs in the
// container name. It is as long as a run id, which the folders of gateways
// leave room for.
func CheckGatewayKey(name string) string {
	sum := sha256.Sum256([]byte(name))
	return checkGatewayPrefix + hex.EncodeToString(sum[:7])
}

// IsCheckGatewayKey reports whether key is one of CheckGatewayKey.
func IsCheckGatewayKey(key string) bool { return strings.HasPrefix(key, checkGatewayPrefix) }
