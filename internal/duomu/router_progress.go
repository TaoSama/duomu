package duomu

import (
	"database/sql"
	"encoding/json"
)

type routerProgress struct {
	fairness     *routerFairness
	turn         *routerTurn
	fresh        bool
	clearPrivate bool
	fallback     *routerFallbackRuntime
	launch       *routerLaunch
	run          *[2]string
	settings     *Settings
	callerTokens *[]routerCallerTokenRecord
}

func (p routerProgress) write(tx *sql.Tx) error {
	data, err := json.Marshal(p.turn)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO kv(k,v) VALUES('router_turn',?), ('router_fresh',?)
		ON CONFLICT(k) DO UPDATE SET v=excluded.v`, string(data), p.fresh)
	if err == nil && p.clearPrivate {
		_, err = tx.Exec(`UPDATE kv SET v=? WHERE k=?`, "", privateAskPaneKey)
	}
	if err != nil {
		return err
	}
	if p.fairness != nil {
		if err := writeRouterProgressKV(tx, routerFairnessKey, *p.fairness); err != nil {
			return err
		}
	}
	if p.fallback != nil {
		if err := writeRouterProgressKV(tx, routerFallbackKey, *p.fallback); err != nil {
			return err
		}
	}
	if p.settings != nil {
		if err := writeRouterProgressKV(tx, "settings", p.settings); err != nil {
			return err
		}
	}
	if p.callerTokens != nil {
		if err := writeRouterProgressKV(tx, routerCallerTokensKVKey, *p.callerTokens); err != nil {
			return err
		}
	}
	if p.launch != nil {
		if err := writeRouterProgressKV(tx, "router_on", p.launch); err != nil {
			return err
		}
		return writeRouterProgressKV(tx, "router_run", p.run)
	}
	return nil
}

func writeRouterProgressKV(tx *sql.Tx, key string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, key, string(data))
	return err
}

func (p routerProgress) publish(sp *Super) {
	sp.routerTurn, sp.routerFresh = p.turn, p.fresh
	if p.fairness != nil {
		sp.publishRouterFairnessLocked(*p.fairness)
	}
	if p.clearPrivate {
		sp.privateAskPane = ""
	}
	if p.fallback != nil {
		sp.publishRouterFallbackLocked(*p.fallback)
	}
	if p.settings != nil {
		sp.st.Settings = *p.settings
		sp.invalidateRouterPrimaryProbeLocked()
	}
	if p.callerTokens != nil {
		sp.routerCallerTokens = *p.callerTokens
	}
	if p.launch != nil {
		sp.invalidateRouterLiveLocked()
		sp.routerRun = p.run
		sp.setRouterLaunchedLocked(p.launch)
	}
}
