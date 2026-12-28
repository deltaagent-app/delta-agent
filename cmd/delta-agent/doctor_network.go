package main

import (
	"context"
	"errors"
	"io/fs"
	"slices"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

var (
	msgNetworkOffline  = i18n.Define("server.health.network.offline", "offline · outbound integrations and remote runners off · agent CLIs and task commands keep their own network access", "Doctor and Settings › Health, offline policy.")
	msgNetworkOnline   = i18n.Define("server.health.network.online", "online · Git remotes, pull requests and GitHub skills allowed · no telemetry", "Doctor and Settings › Health, permitted outbound actions.")
	msgNetworkFeatures = i18n.Define("server.health.network.features", "price refresh {prices, select, yes {on} other {off}}, release check {updates, select, yes {on} other {off}}, plan limits {limits, select, yes {on} other {off}}, webhooks and email {hooks, select, yes {on} other {off}}, single sign-on {oidc, select, yes {on} other {off}}, ACME {acme, select, yes {on} other {off}}, container downloads {containers, select, yes {on} other {off}}", "Doctor and Settings › Health. Features configured to reach external services.")
	msgNetworkLinks    = i18n.Define("server.health.network.links", "Web Push {push, select, yes {on} other {off}}, issue sync {sync, select, yes {on} other {off}}, remote runners {runners, select, yes {configured} other {none}}", "Doctor and Settings › Health. Integrations saved in the database.")
	msgNetworkUnknown  = i18n.Define("server.health.network.unknown", "could not read Web Push, issue sync or runner settings", "Doctor and Settings › Health. Stored integrations could not be checked.")
)

// Report capabilities and configuration without probing a destination or
// printing a credential, URL, device label or project name.
func reportNetwork(ctx context.Context, cfg config.Config, rep health.Reporter) {
	if cfg.Network.Offline {
		rep.Fact(wordedFact("network", msgNetworkOffline, nil))
		return
	}
	rep.Fact(wordedFact("network", msgNetworkOnline, nil))
	limits := slices.ContainsFunc(cfg.AgentKinds(), func(k string) bool { return slices.Contains(config.BuiltinAgentKinds(), k) })
	rep.Fact(wordedFact("outbound", msgNetworkFeatures, i18n.Args{
		"prices": yesNo(cfg.Pricing.RefreshEnabled()), "updates": yesNo(cfg.Updates.Check), "limits": yesNo(limits),
		"hooks": yesNo(len(cfg.Notifications.WebhookDestinations()) != 0),
		"oidc":  yesNo(cfg.Auth.OIDC.Enabled()), "acme": yesNo(cfg.Server.TLS == config.TLSACME), "containers": yesNo(cfg.Container.Enabled),
	}))
	args := i18n.Args{"push": "no", "sync": "no", "runners": "no"}
	st, err := store.OpenReadOnly(ctx, cfg.Server.DB)
	if err == nil {
		defer st.Close()
		devices, e1 := st.ListPushDevices(ctx)
		trackers, e2 := st.ListIssueTrackers(ctx)
		runners, e3 := st.ListRunners(ctx)
		err = errors.Join(e1, e2, e3)
		args["push"] = yesNo(len(devices) > 0)
		args["sync"] = yesNo(slices.ContainsFunc(trackers, func(t model.IssueTracker) bool { return t.Enabled }))
		args["runners"] = yesNo(len(runners) > 0)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		rep.Fact(wordedFact("integrations", msgNetworkUnknown, nil))
		return
	}
	rep.Fact(wordedFact("integrations", msgNetworkLinks, args))
}
