// Package quality implements write-time checks: secret scanning, attribute schemas,
// structural validation and content hashing for deduplication.
package quality

import "kn.local/contextpolicy"

type Finding = contextpolicy.Finding

func ScanSecrets(fields map[string]string, allow []string) []Finding {
	return contextpolicy.ScanSecrets(fields, allow)
}
