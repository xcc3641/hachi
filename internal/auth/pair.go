package auth

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/xcc3641/hachi/pkg/api"
)

// ErrPairCode: the pair code is unknown, used or expired (→ 401 pair_code_invalid).
var ErrPairCode = &api.Error{Code: api.CodePairCodeInvalid, Message: "pair code is unknown, used or expired",
	Status: api.CodePairCodeInvalid.Status()}

// CreatePairCode makes a one-time pair code (8 chars, no look-alikes, valid
// PairCodeTTL). Only its SHA-256 is stored; the code is returned once.
// projectIDs nil = all projects. a.TokenID is recorded as the creator
// (0 = `hachi admin pair` on the server).
func (s *Service) CreatePairCode(ctx context.Context, a Actor, role api.Role, projectIDs []int64, deviceNameHint string) (string, time.Time, error) {
	if !role.Valid() {
		return "", time.Time{}, invalid("role must be admin, member or viewer")
	}
	if len(projectIDs) == 0 {
		projectIDs = nil
	}
	var hint *string
	if h := strings.TrimSpace(deviceNameHint); h != "" {
		hint = &h
	}
	code := newPairCode()
	var expires time.Time
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var id int64
		if err := tx.QueryRow(ctx, `INSERT INTO pair_codes (code_hash, role, project_ids, device_name, expires_at, created_by_token_id)
			VALUES ($1, $2, $3, $4, now() + $5::bigint * interval '1 millisecond', $6) RETURNING id, expires_at`,
			HashToken(code), string(role), projectIDs, hint, s.opt.PairCodeTTL.Milliseconds(), a.tokenID()).
			Scan(&id, &expires); err != nil {
			return err
		}
		var pid int64
		if len(projectIDs) == 1 {
			pid = projectIDs[0]
		}
		return audit(ctx, tx, a, "pair_code.create", pid, "pair_code", strconv.FormatInt(id, 10),
			map[string]any{"role": role, "project_ids": projectIDs, "device_name": deviceNameHint})
	})
	if err != nil {
		return "", time.Time{}, dbErr(err)
	}
	return code, expires, nil
}

// Redeemed is the result of a successful pairing.
type Redeemed struct {
	Token     string // hk_dev_…, shown once
	Principal Principal
	Device    DeviceInfo
}

// RedeemPairCode exchanges a pair code for a new device token. One-time use
// rests on a single UPDATE … WHERE used_at IS NULL AND expires_at > now()
// RETURNING; the device token is inserted in the same transaction. Input is
// normalized (spaces and dashes dropped, upper-cased). Bad, used or expired
// codes → ErrPairCode.
func (s *Service) RedeemPairCode(ctx context.Context, code, deviceName string) (Redeemed, error) {
	norm, ok := NormalizePairCode(code)
	if !ok {
		return Redeemed{}, ErrPairCode
	}
	deviceName = strings.TrimSpace(deviceName)
	if len(deviceName) > 200 {
		return Redeemed{}, invalid("device name must be at most 200 bytes")
	}
	raw := newSecret(PrefixDevice)
	var out Redeemed
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var (
			codeID     int64
			role, hint string
			pids       []int64
		)
		err := tx.QueryRow(ctx, `UPDATE pair_codes SET used_at = now()
			WHERE code_hash = $1 AND used_at IS NULL AND expires_at > now()
			RETURNING id, role, project_ids, coalesce(device_name, '')`, HashToken(norm)).
			Scan(&codeID, &role, &pids, &hint)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPairCode
		}
		if err != nil {
			return err
		}
		name := deviceName
		if name == "" {
			name = hint
		}
		if name == "" {
			name = "device"
		}
		var id int64
		if err := tx.QueryRow(ctx, `INSERT INTO tokens (token_hash, kind, role, project_ids, name, prefix_hint, pair_code_id)
			VALUES ($1, 'device', $2, $3, $4, $5, $6) RETURNING id`,
			HashToken(raw), role, pids, name, prefixHint(raw), codeID).Scan(&id); err != nil {
			return err
		}
		var pid int64
		if len(pids) == 1 {
			pid = pids[0]
		}
		if err := audit(ctx, tx, Actor{TokenID: id, Name: "device:" + name}, "pair_code.redeem", pid,
			"token", strconv.FormatInt(id, 10), map[string]any{"pair_code_id": codeID, "role": role}); err != nil {
			return err
		}
		t, err := s.getToken(ctx, tx, id, deviceKinds)
		if err != nil {
			return err
		}
		out = Redeemed{
			Token:     raw,
			Principal: Principal{TokenID: id, Kind: api.TokenDevice, Role: api.Role(role), ProjectIDs: pids, Name: name},
			Device:    t.device(),
		}
		return nil
	})
	if err != nil {
		return Redeemed{}, dbErr(err)
	}
	return out, nil
}
