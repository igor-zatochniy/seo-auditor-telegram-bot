//go:build integration

package pulse

import "net/http"

// NewTestChecker перевіряє сайти на цьому ж комп'ютері; у звичайній збірці його немає.
func NewTestChecker(transport http.RoundTripper) *Checker { return newChecker(transport) }
