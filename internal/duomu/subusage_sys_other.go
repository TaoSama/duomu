//go:build !darwin

package duomu

import (
	"context"
	"net/http"
	"net/url"
)

func subUsageProxyFunc(req *http.Request) (*url.URL, error) {
	return http.ProxyFromEnvironment(req)
}

func readLocalKeychainSecret(_ context.Context, _ string) ([]byte, bool) {
	return nil, false
}

func readLocalKeychainAccountSecret(_ context.Context, _, _ string) ([]byte, bool) {
	return nil, false
}

func readLocalKeychainAccountSecretStatus(_ context.Context, _, _ string) ([]byte, subUsageCredState) {
	return nil, credMissing
}

func readLocalKeychainMeta(_ context.Context, _, _ string) (keychainMeta, bool) {
	return keychainMeta{}, false
}

func readLocalKeychainMetaStatus(_ context.Context, _, _ string) (keychainMeta, subUsageCredState) {
	return keychainMeta{}, credMissing
}
