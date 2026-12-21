package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"sort"
	"strings"
)

type credentialHelperRequest struct {
	URI string `json:"uri"`
}

type credentialHelperResponse struct {
	Headers map[string][]string `json:"headers"`
}

// runCredentialHelper invokes a Bazel-compatible credential helper executable
// with `get` and a JSON request containing the target URI on stdin, returning
// the parsed response headers in deterministic order.
func runCredentialHelper(helperPath, uri string) ([][2]string, error) {
	reqBody, err := json.Marshal(credentialHelperRequest{URI: uri})
	if err != nil {
		return nil, fmt.Errorf("marshaling credential helper request: %w", err)
	}

	cmd := exec.Command(helperPath, "get")
	cmd.Stdin = bytes.NewReader(reqBody)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("running credential helper %s: %w: %s", helperPath, err, msg)
		}
		return nil, fmt.Errorf("running credential helper %s: %w", helperPath, err)
	}

	var resp credentialHelperResponse
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		return nil, fmt.Errorf("parsing credential helper %s output: %w", helperPath, err)
	}

	keys := make([]string, 0, len(resp.Headers))
	for k := range resp.Headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var out [][2]string
	for _, k := range keys {
		for _, v := range resp.Headers[k] {
			out = append(out, [2]string{k, v})
		}
	}
	return out, nil
}
