// Filter harness: stdin bytes -> chunked Feed -> stdout; stats to stderr.
package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
)

func main() {
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	chunk := len(data)
	if v := os.Getenv("NORMALIZER_CHUNK"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			chunk = n
		}
	}
	nz := NewFlvTimestampNormalizer()
	var out []byte
	for i := 0; i < len(data); i += chunk {
		end := i + chunk
		if end > len(data) {
			end = len(data)
		}
		out = append(out, nz.Feed(data[i:end])...)
	}
	out = append(out, nz.Finish()...)
	_, _ = os.Stdout.Write(out)
	fmt.Fprintf(os.Stderr, "splices=%d reconnects=%d tags=%d avc_changed=%v outlen=%d\n",
		nz.splices, nz.reconnects, nz.tagCount, nz.avcConfigChanged, len(out))
}
