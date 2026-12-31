# Offline dependencies

Dependencies are sourced from Debian packages installed on the development host because the Go module proxy is unavailable. Local module replacements permit reproducible offline compilation. Original copyright notices are retained in each directory.

- github.com/lib/pq: Debian 1.10.7-2
- golang.org/x/crypto: Debian 1:0.4.0-1, argon2 and blake2b packages
- golang.org/x/sys: cpu package, required by the above
- golang.org/x/net: html and atom packages, used by the declarative web connector

This is temporary dependency packaging. Restoring upstream module resolution requires replacing the local replacements and generating go.sum.
