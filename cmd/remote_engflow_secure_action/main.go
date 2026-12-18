// Command remote_engflow_secure_action is the prebuilt helper tool shipped
// with this ruleset. Each release of the ruleset pins exactly one version of
// this binary; see //remote_engflow_secure_action/private:versions.bzl.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "remote_engflow_secure_action: stub binary; replace main() with the real implementation")
	os.Exit(1)
}
