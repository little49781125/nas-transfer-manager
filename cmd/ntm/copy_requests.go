package main

// The key is not the job ID and contains no credential. The receiving node's
// existing durable job record is the authority for repeats, including through a
// different web node. Keep the request field out of the stored job schema.
type copyRequest struct {
	jobSpec
	RequestKey string `json:"request_key,omitempty"`
}

func copyRequestID(targetIdentity, key string) string {
	return shaHex([]byte("ntm-copy-request-v1\n" + targetIdentity + "\n" + key))
}
