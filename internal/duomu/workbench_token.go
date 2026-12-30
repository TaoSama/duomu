package duomu

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A module's token belongs to the site it was entered for: scheme, host and
// port. Reading from another site needs a token of its own, and going back
// does not revive the old one. secrets.json keeps the site beside the token
// under "<id>@site", which no module ID can be.

const wbTokenSite = "@site"

var errWBSourceChanged = errors.New("数据地址刚改过，请重试")

func (wb *workbench) secretsPath() string { return filepath.Join(wb.dir, "secrets.json") }

func (wb *workbench) secrets() (map[string]string, error) {
	m := map[string]string{}
	b, err := os.ReadFile(wb.secretsPath())
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", wb.secretsPath(), err)
	}
	return m, nil
}

func (wb *workbench) writeSecrets(m map[string]string) error {
	return writePrivate(wb.secretsPath(), m)
}

// wbTokenFor is the token kept for m, unless it was entered for another site.
// One stored without a site belongs to where m reads now.
func wbTokenFor(secrets map[string]string, m WBModule) string {
	if site := secrets[m.ID+wbTokenSite]; site != "" && site != wbOrigin(m.Feed) {
		return ""
	}
	return secrets[m.ID]
}

// putToken keeps a token for the site m reads. Without an address yet, the
// first one m gets will be its site.
func putToken(secrets map[string]string, m WBModule, token string) {
	secrets[m.ID] = token
	if m.Feed != "" {
		secrets[m.ID+wbTokenSite] = wbOrigin(m.Feed)
	}
}

// bindTokens names the site of tokens stored before sites were kept. It runs
// at startup and before a layout changes, so a source that moves cannot take
// its token along.
func (wb *workbench) bindTokens() error {
	wb.mu.Lock()
	defer wb.mu.Unlock()
	secrets, err := wb.secrets()
	if err != nil {
		return err
	}
	bound := maps.Clone(secrets)
	for _, m := range wb.cfg.Modules {
		if secrets[m.ID] != "" && secrets[m.ID+wbTokenSite] == "" {
			putToken(bound, m, secrets[m.ID])
		}
	}
	if maps.Equal(bound, secrets) {
		return nil
	}
	return wb.writeSecrets(bound)
}

// dropTokens forgets the tokens that no module in c may use.
func (wb *workbench) dropTokens(c wbConfig) error {
	wb.mu.Lock()
	defer wb.mu.Unlock()
	secrets, err := wb.secrets()
	if err != nil {
		return err
	}
	keep := map[string]string{}
	for _, m := range c.Modules {
		if token := wbTokenFor(secrets, m); token != "" {
			putToken(keep, m, token)
		}
	}
	if maps.Equal(keep, secrets) {
		return nil
	}
	return wb.writeSecrets(keep)
}

func (wb *workbench) setToken(id, token string) error {
	if len(token) > wbMaxToken || strings.ContainsAny(token, "\r\n") {
		return errors.New("token 太长或含换行")
	}
	wb.mu.Lock()
	defer wb.mu.Unlock()
	i := slices.IndexFunc(wb.cfg.Modules, func(m WBModule) bool { return m.ID == id })
	if i < 0 {
		return fmt.Errorf("没有模块 %q", id)
	}
	secrets, err := wb.secrets()
	if err != nil {
		return err
	}
	delete(secrets, id)
	delete(secrets, id+wbTokenSite)
	if token != "" {
		putToken(secrets, wb.cfg.Modules[i], token)
	}
	return wb.writeSecrets(secrets)
}

// token is what a read of m may send. m can be a while old by then, so its
// source must still be the module's.
func (wb *workbench) token(m WBModule) (string, error) {
	wb.mu.Lock()
	defer wb.mu.Unlock()
	if now, ok := wb.moduleLocked(m.ID); ok && wbOrigin(now.Feed) != wbOrigin(m.Feed) {
		return "", errWBSourceChanged
	}
	secrets, err := wb.secrets()
	return wbTokenFor(secrets, m), err
}
