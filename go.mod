module info-radar

go 1.19

require (
	github.com/lib/pq v1.10.7
	golang.org/x/crypto v0.4.0
	golang.org/x/net v0.7.0
	golang.org/x/sys v0.3.0
)

replace github.com/lib/pq => ./third_party/libpq

replace golang.org/x/crypto => ./third_party/crypto

replace golang.org/x/net => ./third_party/net

replace golang.org/x/sys => ./third_party/sys
