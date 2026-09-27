package main

import (
	"sort"
	"time"
)

type nativeQuotaRequest struct {
	AuthID   string         `json:"auth_id"`
	Metadata map[string]any `json:"metadata"`
}

// Cap short-lived CLI probes when CPA refreshes a large account pool.
var nativeQuotaGate = make(chan struct{}, 2)

func fetchNativeQuota(req nativeQuotaRequest) (normalizedQuotaResponse, error) {
	p := currentPool()
	if p == nil {
		return normalizedQuotaResponse{}, pError("pool_missing", "AGY account storage is not configured", 409)
	}
	id := authAccountID(req.AuthID, req.Metadata)
	if id == "" {
		return normalizedQuotaResponse{}, pError("auth_required", "Select an AGY authentication file", 400)
	}
	if !accountAuthenticated(p, id) {
		return normalizedQuotaResponse{}, pError("auth_missing", "AGY account needs OAuth login", 401)
	}
	nativeQuotaGate <- struct{}{}
	defer func() { <-nativeQuotaGate }()
	deadline := time.Now().Add(40 * time.Second)
	var release func()
	var err error
	for {
		release, err = p.reserveAccount(id)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			return normalizedQuotaResponse{}, err
		}
		time.Sleep(250 * time.Millisecond)
	}
	defer release()
	if err := refreshQuota(p, id, currentConfig()); err != nil {
		return normalizedQuotaResponse{}, err
	}
	return quotaResponseForAccount(p, id), nil
}

func quotaResponseForAccount(p *accountPool, id string) normalizedQuotaResponse {
	response := normalizedQuotaResponse{Groups: []normalizedQuotaGroup{}}
	quota := quotaForAccount(p, id)
	buckets, _ := quota["buckets"].(map[string]quotaBucket)
	ids := make([]string, 0, len(buckets))
	for key := range buckets {
		ids = append(ids, key)
	}
	sort.Strings(ids)
	for _, key := range ids {
		b := buckets[key]
		response.Groups = append(response.Groups, normalizedQuotaGroup{DisplayName: key, Buckets: []normalizedQuotaBucket{{Window: key, RemainingFraction: b.RemainingFraction, ResetTime: b.ResetTime}}})
	}
	return response
}

type normalizedQuotaBucket struct {
	Window            string  `json:"window"`
	RemainingFraction float64 `json:"remainingFraction"`
	ResetTime         string  `json:"resetTime,omitempty"`
}

type normalizedQuotaGroup struct {
	DisplayName string                  `json:"displayName"`
	Buckets     []normalizedQuotaBucket `json:"buckets"`
}

type normalizedQuotaResponse struct {
	Groups []normalizedQuotaGroup `json:"groups"`
}

func fetchPoolQuota() normalizedQuotaResponse {
	response := normalizedQuotaResponse{Groups: []normalizedQuotaGroup{}}
	p := currentPool()
	if p == nil {
		return response
	}
	for _, account := range p.snapshot() {
		id := account["id"].(string)
		quota := quotaForAccount(p, id)
		buckets, ok := quota["buckets"].(map[string]quotaBucket)
		if !ok || len(buckets) == 0 {
			continue
		}
		group := normalizedQuotaGroup{DisplayName: account["label"].(string), Buckets: []normalizedQuotaBucket{}}
		ids := make([]string, 0, len(buckets))
		for bucketID := range buckets {
			ids = append(ids, bucketID)
		}
		sort.Strings(ids)
		for _, bucketID := range ids {
			value := buckets[bucketID]
			group.Buckets = append(group.Buckets, normalizedQuotaBucket{
				Window: bucketID, RemainingFraction: value.RemainingFraction, ResetTime: value.ResetTime,
			})
		}
		response.Groups = append(response.Groups, group)
	}
	return response
}
