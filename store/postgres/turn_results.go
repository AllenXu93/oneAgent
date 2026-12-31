package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
)

const turnResultSchema = `
CREATE TABLE IF NOT EXISTS turn_image_blobs (
    digest text PRIMARY KEY,
    data bytea NOT NULL
);
CREATE TABLE IF NOT EXISTS turn_images (
    machine text NOT NULL,
    engine text NOT NULL,
    native_id text NOT NULL,
    id text NOT NULL,
    turn_id text NOT NULL,
    asset jsonb NOT NULL,
    digest text REFERENCES turn_image_blobs(digest),
    source_generation bigint NOT NULL DEFAULT 0,
    bound_cwd text NOT NULL DEFAULT '',
    summary_revision bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (machine, engine, native_id, id)
);
ALTER TABLE turn_images ADD COLUMN IF NOT EXISTS source_generation bigint NOT NULL DEFAULT 0;
ALTER TABLE turn_images ADD COLUMN IF NOT EXISTS summary_revision bigint NOT NULL DEFAULT 0;
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS source_generation bigint NOT NULL DEFAULT 0;
DO $$
BEGIN
	IF NOT EXISTS (
		SELECT 1 FROM pg_attribute
		WHERE attrelid = 'turn_images'::regclass
		  AND attname = 'bound_cwd'
		  AND NOT attisdropped
	) THEN
		ALTER TABLE turn_images ADD COLUMN bound_cwd text NOT NULL DEFAULT '';
		UPDATE turn_images i
		SET bound_cwd = COALESCE(NULLIF(rtrim(regexp_replace(s.cwd, '/+', '/', 'g'), '/'), ''), '/')
		FROM sessions s
		WHERE s.machine = i.machine
		  AND s.engine = i.engine
		  AND s.native_id = i.native_id
		  AND i.bound_cwd = ''
		  AND i.digest IS NOT NULL
		  AND s.cwd <> ''
		  AND i.source_generation <= s.source_generation;
	END IF;
END $$;
DO $$
BEGIN
	IF NOT EXISTS (
		SELECT 1 FROM pg_attribute
		WHERE attrelid = 'events'::regclass
		  AND attname = 'source_generation'
		  AND NOT attisdropped
	) THEN
		ALTER TABLE events ADD COLUMN source_generation bigint NOT NULL DEFAULT 0;
		UPDATE events e
		SET source_generation = s.source_generation
		FROM sessions s
		WHERE s.machine = e.machine
		  AND s.engine = e.engine
		  AND s.native_id = e.native_id
		  AND s.source_generation > 0
		  AND e.source_generation = 0;
	END IF;
END $$;
CREATE TABLE IF NOT EXISTS session_generation_floors (
    machine text NOT NULL,
    engine text NOT NULL,
    native_id text NOT NULL,
    min_generation bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (machine, engine, native_id)
);
CREATE TABLE IF NOT EXISTS turn_result_summaries (
    machine text NOT NULL,
    engine text NOT NULL,
    native_id text NOT NULL,
    turn_id text NOT NULL,
    body jsonb NOT NULL,
    source_generation bigint NOT NULL DEFAULT 0,
    summary_revision bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (machine, engine, native_id, turn_id)
);
ALTER TABLE turn_result_summaries ADD COLUMN IF NOT EXISTS source_generation bigint NOT NULL DEFAULT 0;
ALTER TABLE turn_result_summaries ADD COLUMN IF NOT EXISTS summary_revision bigint NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS turn_result_summaries_images_gin
    ON turn_result_summaries USING gin ((body->'images') jsonb_path_ops);
CREATE TABLE IF NOT EXISTS turn_image_cwd_staging (
    machine text NOT NULL,
    engine text NOT NULL,
    native_id text NOT NULL,
    id text NOT NULL,
    bound_cwd text NOT NULL,
    turn_id text NOT NULL,
    asset jsonb NOT NULL,
    digest text REFERENCES turn_image_blobs(digest),
    source_generation bigint NOT NULL DEFAULT 0,
    summary_revision bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (machine, engine, native_id, id, bound_cwd)
);
ALTER TABLE turn_image_cwd_staging ADD COLUMN IF NOT EXISTS summary_revision bigint NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS turn_image_pruned (
    machine text NOT NULL,
    engine text NOT NULL,
    native_id text NOT NULL,
    turn_id text NOT NULL,
    id text NOT NULL,
    source_generation bigint NOT NULL DEFAULT 0,
    pruned_digests text[] NOT NULL DEFAULT '{}',
    summary_revision bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (machine, engine, native_id, turn_id, id)
);
ALTER TABLE turn_image_pruned ADD COLUMN IF NOT EXISTS pruned_digests text[] NOT NULL DEFAULT '{}';
ALTER TABLE turn_image_pruned ADD COLUMN IF NOT EXISTS summary_revision bigint NOT NULL DEFAULT 0;
CREATE TABLE IF NOT EXISTS turn_image_pruned_candidates (
    machine text NOT NULL,
    engine text NOT NULL,
    native_id text NOT NULL,
    turn_id text NOT NULL,
    id text NOT NULL,
    source_generation bigint NOT NULL DEFAULT 0,
    digest text NOT NULL REFERENCES turn_image_blobs(digest),
    asset jsonb NOT NULL,
    bound_cwd text NOT NULL DEFAULT '',
    bound_cwds text[] NOT NULL DEFAULT '{}',
    summary_revision bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (machine, engine, native_id, turn_id, id, source_generation, digest)
);
ALTER TABLE turn_image_pruned_candidates ADD COLUMN IF NOT EXISTS bound_cwds text[] NOT NULL DEFAULT '{}';
ALTER TABLE turn_image_pruned_candidates ADD COLUMN IF NOT EXISTS summary_revision bigint NOT NULL DEFAULT 0;
DO $$
BEGIN
	IF EXISTS (
		SELECT 1 FROM pg_attribute
		WHERE attrelid = 'turn_image_pruned'::regclass
		  AND attname = 'pending_digest'
		  AND NOT attisdropped
	) THEN
		-- Copy Round 57 pending_* candidates into turn_image_pruned_candidates
		-- without dropping legacy columns so running Round 57 instances keep
		-- operating cleanly during rolling upgrades (see docs/modules/store.md).
		INSERT INTO turn_image_pruned_candidates(machine,engine,native_id,turn_id,id,source_generation,digest,asset,bound_cwd,bound_cwds)
		SELECT machine,engine,native_id,turn_id,id,source_generation,pending_digest,pending_asset,COALESCE(pending_bound_cwd,''),
		       CASE WHEN COALESCE(pending_bound_cwd,'') <> '' THEN ARRAY[pending_bound_cwd] ELSE '{}'::text[] END
		FROM turn_image_pruned
		WHERE pending_digest IS NOT NULL AND pending_digest <> '' AND pending_asset IS NOT NULL
		ON CONFLICT (machine,engine,native_id,turn_id,id,source_generation,digest) DO NOTHING;
	END IF;
END $$;
CREATE TABLE IF NOT EXISTS turn_image_uploads (
    machine text NOT NULL,
    owner text NOT NULL,
    id text NOT NULL,
    mime text NOT NULL,
    data bytea NOT NULL,
    expires_at timestamptz NOT NULL,
    PRIMARY KEY(machine, owner, id)
);
CREATE INDEX IF NOT EXISTS turn_image_uploads_expiry ON turn_image_uploads(expires_at);
CREATE INDEX IF NOT EXISTS commands_transient_results ON commands(machine,created_at) WHERE payload->>'kind'='turn_result';
CREATE INDEX IF NOT EXISTS commands_browse_dirs ON commands(machine,created_at) WHERE payload->>'kind'='browse_dirs';
ALTER TABLE commands ADD COLUMN IF NOT EXISTS request_key text;
CREATE UNIQUE INDEX IF NOT EXISTS commands_request_key ON commands (machine, request_key) WHERE request_key IS NOT NULL;
-- Rolling-upgrade DB guard: prevent pre-revision gateway replicas (which do not
-- set oneagent.summary_writer='v2' and do not touch summary_revision) from
-- overwriting revisioned rows at the same generation while preserving their
-- higher-generation resets and unversioned writes.
CREATE OR REPLACE FUNCTION guard_turn_result_revision() RETURNS trigger AS $$
BEGIN
	IF current_setting('oneagent.summary_writer', true) IS DISTINCT FROM 'v2' THEN
		IF OLD.summary_revision > 0 THEN
			IF NEW.source_generation <= OLD.source_generation THEN
				RETURN NULL;
			END IF;
			IF TG_TABLE_NAME IN ('turn_images', 'turn_image_cwd_staging') THEN
				IF EXISTS (
					SELECT 1 FROM turn_result_summaries r
					WHERE r.machine = OLD.machine AND r.engine = OLD.engine AND r.native_id = OLD.native_id
					  AND r.source_generation >= NEW.source_generation
					  AND r.summary_revision > 0
					  AND (r.turn_id = OLD.turn_id OR r.body->'images' @> jsonb_build_array(jsonb_build_object('id', OLD.id)))
				) THEN
					RETURN NULL;
				END IF;
			END IF;
			NEW.summary_revision := 0;
			RETURN NEW;
		END IF;
		IF TG_TABLE_NAME IN ('turn_images', 'turn_image_cwd_staging') THEN
			IF EXISTS (
				SELECT 1 FROM turn_result_summaries r
				WHERE r.machine = OLD.machine AND r.engine = OLD.engine AND r.native_id = OLD.native_id
				  AND r.source_generation >= GREATEST(OLD.source_generation, NEW.source_generation)
				  AND r.summary_revision > 0
				  AND (r.turn_id = OLD.turn_id OR r.body->'images' @> jsonb_build_array(jsonb_build_object('id', OLD.id)))
			) THEN
				RETURN NULL;
			END IF;
		END IF;
		RETURN NEW;
	END IF;
	IF OLD.summary_revision > 0 AND NEW.source_generation = OLD.source_generation
	   AND NEW.turn_id = OLD.turn_id AND NEW.summary_revision < OLD.summary_revision THEN
		RETURN NULL;
	END IF;
	RETURN NEW;
END;
$$ LANGUAGE plpgsql;
CREATE OR REPLACE FUNCTION guard_turn_image_revision_delete() RETURNS trigger AS $$
BEGIN
	IF current_setting('oneagent.summary_writer', true) IS DISTINCT FROM 'v2' THEN
		IF EXISTS (
			SELECT 1 FROM turn_result_summaries r
			WHERE r.machine = OLD.machine AND r.engine = OLD.engine AND r.native_id = OLD.native_id
			  AND r.source_generation >= OLD.source_generation
			  AND r.summary_revision > 0
			  AND r.body->'images' @> jsonb_build_array(jsonb_build_object('id', OLD.id, 'status', 'ready'))
		) THEN
			RETURN NULL;
		END IF;
		IF OLD.summary_revision > 0 OR EXISTS (
			SELECT 1 FROM turn_result_summaries r
			WHERE r.machine = OLD.machine AND r.engine = OLD.engine AND r.native_id = OLD.native_id
			  AND r.turn_id = OLD.turn_id
			  AND r.source_generation = OLD.source_generation
			  AND r.summary_revision > 0
		) THEN
			IF EXISTS (
				SELECT 1 FROM session_generation_floors f
				WHERE f.machine = OLD.machine AND f.engine = OLD.engine AND f.native_id = OLD.native_id
				  AND f.min_generation > OLD.source_generation
			) OR EXISTS (
				SELECT 1 FROM turn_result_summaries r
				WHERE r.machine = OLD.machine AND r.engine = OLD.engine AND r.native_id = OLD.native_id
				  AND r.turn_id = OLD.turn_id AND r.source_generation > OLD.source_generation
			) THEN
				RETURN OLD;
			END IF;
			RETURN NULL;
		END IF;
	END IF;
	RETURN OLD;
END;
$$ LANGUAGE plpgsql;
CREATE OR REPLACE FUNCTION guard_turn_image_revision_insert() RETURNS trigger AS $$
BEGIN
	IF current_setting('oneagent.summary_writer', true) IS DISTINCT FROM 'v2' THEN
		PERFORM pg_advisory_xact_lock(hashtextextended(NEW.machine || ':' || NEW.engine || ':' || NEW.native_id, 7501002));
		IF EXISTS (
			SELECT 1 FROM session_generation_floors f
			WHERE f.machine = NEW.machine AND f.engine = NEW.engine AND f.native_id = NEW.native_id
			  AND f.min_generation > NEW.source_generation
		) THEN
			RETURN NULL;
		END IF;
		IF EXISTS (
			SELECT 1 FROM turn_image_pruned p
			WHERE p.machine = NEW.machine AND p.engine = NEW.engine AND p.native_id = NEW.native_id
			  AND p.id = NEW.id
			  AND (NEW.turn_id = '' OR p.turn_id = NEW.turn_id)
			  AND p.source_generation >= NEW.source_generation
		) AND NOT EXISTS (
			SELECT 1 FROM turn_result_summaries r
			WHERE r.machine = NEW.machine AND r.engine = NEW.engine AND r.native_id = NEW.native_id
			  AND (NEW.turn_id = '' OR r.turn_id = NEW.turn_id)
			  AND r.source_generation = NEW.source_generation
			  AND NEW.digest IS NOT NULL AND NEW.digest <> ''
			  AND r.body->'images' @> jsonb_build_array(jsonb_build_object('id', NEW.id, 'status', 'ready', 'version', NEW.digest))
		) THEN
			RETURN NULL;
		END IF;
		IF NEW.turn_id <> '' AND EXISTS (
			SELECT 1 FROM turn_result_summaries r
			WHERE r.machine = NEW.machine AND r.engine = NEW.engine AND r.native_id = NEW.native_id
			  AND r.turn_id = NEW.turn_id
			  AND r.source_generation >= NEW.source_generation
			  AND r.summary_revision > 0
			  AND NOT (
			      r.source_generation = NEW.source_generation
			      AND NEW.digest IS NOT NULL AND NEW.digest <> ''
			      AND COALESCE(r.body->'images' @> jsonb_build_array(jsonb_build_object('id', NEW.id, 'status', 'ready', 'version', NEW.digest)), false)
			  )
		) THEN
			RETURN NULL;
		END IF;
	END IF;
	RETURN NEW;
END;
$$ LANGUAGE plpgsql;
CREATE OR REPLACE FUNCTION guard_turn_image_pruned_legacy() RETURNS trigger AS $$
BEGIN
	IF current_setting('oneagent.summary_writer', true) IS DISTINCT FROM 'v2' THEN
		IF EXISTS (
			SELECT 1 FROM turn_result_summaries r
			WHERE r.machine = NEW.machine AND r.engine = NEW.engine
			  AND r.native_id = NEW.native_id AND r.turn_id = NEW.turn_id
			  AND r.source_generation >= NEW.source_generation
			  AND r.summary_revision > 0
		) THEN
			RETURN NULL;
		END IF;
	END IF;
	RETURN NEW;
END;
$$ LANGUAGE plpgsql;
DO $$
BEGIN
	IF NOT EXISTS (
		SELECT 1 FROM pg_trigger
		WHERE tgrelid = 'turn_result_summaries'::regclass
		  AND tgname = 'trg_guard_turn_result_summaries_revision'
		  AND NOT tgisinternal
	) THEN
		CREATE TRIGGER trg_guard_turn_result_summaries_revision
			BEFORE UPDATE ON turn_result_summaries
			FOR EACH ROW EXECUTE FUNCTION guard_turn_result_revision();
	END IF;
	IF NOT EXISTS (
		SELECT 1 FROM pg_trigger
		WHERE tgrelid = 'turn_images'::regclass
		  AND tgname = 'trg_guard_turn_images_revision'
		  AND NOT tgisinternal
	) THEN
		CREATE TRIGGER trg_guard_turn_images_revision
			BEFORE UPDATE ON turn_images
			FOR EACH ROW EXECUTE FUNCTION guard_turn_result_revision();
	END IF;
	IF NOT EXISTS (
		SELECT 1 FROM pg_trigger
		WHERE tgrelid = 'turn_images'::regclass
		  AND tgname = 'trg_guard_turn_images_revision_insert'
		  AND NOT tgisinternal
	) THEN
		CREATE TRIGGER trg_guard_turn_images_revision_insert
			BEFORE INSERT ON turn_images
			FOR EACH ROW EXECUTE FUNCTION guard_turn_image_revision_insert();
	END IF;
	IF NOT EXISTS (
		SELECT 1 FROM pg_trigger
		WHERE tgrelid = 'turn_images'::regclass
		  AND tgname = 'trg_guard_turn_images_revision_delete'
		  AND NOT tgisinternal
	) THEN
		CREATE TRIGGER trg_guard_turn_images_revision_delete
			BEFORE DELETE ON turn_images
			FOR EACH ROW EXECUTE FUNCTION guard_turn_image_revision_delete();
	END IF;
	IF NOT EXISTS (
		SELECT 1 FROM pg_trigger
		WHERE tgrelid = 'turn_image_cwd_staging'::regclass
		  AND tgname = 'trg_guard_turn_image_cwd_staging_revision_insert'
		  AND NOT tgisinternal
	) THEN
		CREATE TRIGGER trg_guard_turn_image_cwd_staging_revision_insert
			BEFORE INSERT ON turn_image_cwd_staging
			FOR EACH ROW EXECUTE FUNCTION guard_turn_image_revision_insert();
	END IF;
	IF NOT EXISTS (
		SELECT 1 FROM pg_trigger
		WHERE tgrelid = 'turn_image_cwd_staging'::regclass
		  AND tgname = 'trg_guard_turn_image_cwd_staging_revision'
		  AND NOT tgisinternal
	) THEN
		CREATE TRIGGER trg_guard_turn_image_cwd_staging_revision
			BEFORE UPDATE ON turn_image_cwd_staging
			FOR EACH ROW EXECUTE FUNCTION guard_turn_result_revision();
	END IF;
	IF NOT EXISTS (
		SELECT 1 FROM pg_trigger
		WHERE tgrelid = 'turn_image_cwd_staging'::regclass
		  AND tgname = 'trg_guard_turn_image_cwd_staging_revision_delete'
		  AND NOT tgisinternal
	) THEN
		CREATE TRIGGER trg_guard_turn_image_cwd_staging_revision_delete
			BEFORE DELETE ON turn_image_cwd_staging
			FOR EACH ROW EXECUTE FUNCTION guard_turn_image_revision_delete();
	END IF;
	IF NOT EXISTS (
		SELECT 1 FROM pg_trigger
		WHERE tgrelid = 'turn_image_pruned'::regclass
		  AND tgname = 'trg_guard_turn_image_pruned_legacy_insert'
		  AND NOT tgisinternal
	) THEN
		CREATE TRIGGER trg_guard_turn_image_pruned_legacy_insert
			BEFORE INSERT ON turn_image_pruned
			FOR EACH ROW EXECUTE FUNCTION guard_turn_image_pruned_legacy();
	END IF;
END $$;
`

func (s *Store) PutTurnImage(ctx context.Context, item store.TurnImage) error {
	// Persist immutable content-addressed blob bytes inside tx BEFORE acquiring
	// the per-ref advisory lock so (1) lock order matches pre-branch 69f3b63
	// Gateways (turn_image_blobs -> 7501002), eliminating 40P01 deadlocks, and
	// (2) rejected or no-op uploads roll back cleanly without leaving orphan
	// rows in turn_image_blobs. Existing blobs only hit the PK index (no TOAST).
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var digest string
	if len(item.Data) > 0 {
		digest = turnresult.Digest(item.Data)
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM turn_image_blobs WHERE digest=$1)`, digest).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			if _, err := tx.Exec(ctx, `INSERT INTO turn_image_blobs(digest,data) VALUES($1,$2)
				ON CONFLICT DO NOTHING`, digest, item.Data); err != nil {
				return err
			}
		}
	}
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 7501002)), set_config('oneagent.summary_writer', 'v2', true)`, item.Ref.String()); err != nil {
		return err
	}
	var floor int64
	if err := tx.QueryRow(ctx, `SELECT min_generation FROM session_generation_floors
		WHERE machine=$1 AND engine=$2 AND native_id=$3`,
		item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID).Scan(&floor); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var sessGen int64
	var sessOwner, sessCWD string
	sessErr := tx.QueryRow(ctx, `SELECT source_generation, owner, cwd FROM sessions
		WHERE machine=$1 AND engine=$2 AND native_id=$3`,
		item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID).Scan(&sessGen, &sessOwner, &sessCWD)
	if sessErr != nil && !errors.Is(sessErr, pgx.ErrNoRows) {
		return sessErr
	}
	var existingDigest, existingBoundCWD, existingTurnID string
	var existingGen, existingSummaryRev int64
	var existingAsset []byte
	prevErr := tx.QueryRow(ctx, `SELECT COALESCE(digest,''), source_generation, bound_cwd, turn_id, summary_revision, asset FROM turn_images
		WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4`,
		item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID, item.Asset.ID).Scan(&existingDigest, &existingGen, &existingBoundCWD, &existingTurnID, &existingSummaryRev, &existingAsset)
	if prevErr != nil && !errors.Is(prevErr, pgx.ErrNoRows) {
		return prevErr
	}
	var maxStagedGen int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(source_generation), 0) FROM turn_image_cwd_staging
		WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4`,
		item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID, item.Asset.ID).Scan(&maxStagedGen); err != nil {
		return err
	}
	var maxSumGen int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(source_generation), 0) FROM turn_result_summaries
		WHERE machine=$1 AND engine=$2 AND native_id=$3`,
		item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID).Scan(&maxSumGen); err != nil {
		return err
	}
	remoteGen := floor
	if sessErr == nil && sessGen > remoteGen {
		remoteGen = sessGen
	}
	if prevErr == nil && existingGen > remoteGen {
		remoteGen = existingGen
	}
	if maxStagedGen > remoteGen {
		remoteGen = maxStagedGen
	}
	if maxSumGen > remoteGen {
		remoteGen = maxSumGen
	}
	if item.SourceGeneration < remoteGen {
		return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: sessOwner, OwnerKnown: sessErr == nil}
	}
	if sessErr == nil && sessOwner != "" && item.SourceGeneration <= sessGen {
		return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: sessOwner, OwnerKnown: true}
	}
	origSummaryRev := item.SummaryRevision
	tombstoneAuthorized := false
	zeroRevChecked := false
	zeroRevMatched := false
	zeroRevTurn := ""
	var zeroRevRev int64
	lookupZeroRevSummary := func() (bool, string, int64, error) {
		if zeroRevChecked {
			return zeroRevMatched, zeroRevTurn, zeroRevRev, nil
		}
		zeroRevChecked = true
		if origSummaryRev != 0 || digest == "" {
			return false, "", 0, nil
		}
		probe, merr := json.Marshal([]struct {
			ID      string `json:"id"`
			Status  string `json:"status"`
			Version string `json:"version"`
		}{{ID: item.Asset.ID, Status: "ready", Version: digest}})
		if merr != nil {
			return false, "", 0, merr
		}
		var authTurn string
		var authRev int64
		serr := tx.QueryRow(ctx, `SELECT r.turn_id, r.summary_revision FROM turn_result_summaries r
			WHERE r.machine=$1 AND r.engine=$2 AND r.native_id=$3
			  AND ($4='' OR r.turn_id=$4)
			  AND r.source_generation=$5
			  AND r.body->'images' @> $6::jsonb
			ORDER BY r.summary_revision DESC, r.turn_id DESC
			LIMIT 1`,
			item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID, item.TurnID, item.SourceGeneration, probe).Scan(&authTurn, &authRev)
		if serr == nil {
			zeroRevMatched = true
			zeroRevTurn = authTurn
			zeroRevRev = authRev
			return true, authTurn, authRev, nil
		}
		if !errors.Is(serr, pgx.ErrNoRows) {
			return false, "", 0, serr
		}
		return false, "", 0, nil
	}
	if origSummaryRev == 0 && item.TurnID == "" && digest != "" {
		matched, authTurn, authRev, aerr := lookupZeroRevSummary()
		if aerr != nil {
			return aerr
		}
		if matched {
			if authTurn != "" {
				item.TurnID = authTurn
			}
			if authRev > 0 {
				item.SummaryRevision = authRev
			}
		}
	}
	boundCWD := ""
	if cleanSrc := clean(item.SourceCWD); cleanSrc != "" {
		boundCWD = filepath.Clean(cleanSrc)
	}
	cleanSessCWD := ""
	if sessErr == nil && sessCWD != "" {
		cleanSessCWD = filepath.Clean(sessCWD)
	}
	blockedByTurnSum := false
	if item.TurnID != "" && origSummaryRev == 0 {
		var curSumGen, curSumRev int64
		if serr := tx.QueryRow(ctx, `SELECT source_generation, summary_revision FROM turn_result_summaries
			WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4`,
			item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID, item.TurnID).Scan(&curSumGen, &curSumRev); serr == nil {
			if curSumGen == item.SourceGeneration && curSumRev > 0 {
				blockedByTurnSum = true
			}
		} else if !errors.Is(serr, pgx.ErrNoRows) {
			return serr
		}
	}
	if item.TurnID != "" && item.SummaryRevision > 0 && origSummaryRev > 0 {
		if prevErr == nil && existingGen == item.SourceGeneration && existingTurnID == item.TurnID && existingSummaryRev > item.SummaryRevision {
			return &store.StaleSummaryRevisionError{CurrentRevision: existingSummaryRev}
		}
		var curSumGen, curSumRev int64
		if serr := tx.QueryRow(ctx, `SELECT source_generation, summary_revision FROM turn_result_summaries
			WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4`,
			item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID, item.TurnID).Scan(&curSumGen, &curSumRev); serr == nil {
			if curSumGen == item.SourceGeneration && curSumRev > item.SummaryRevision {
				return &store.StaleSummaryRevisionError{CurrentRevision: curSumRev}
			}
		} else if !errors.Is(serr, pgx.ErrNoRows) {
			return serr
		}
	} else if origSummaryRev == 0 && item.SummaryRevision == 0 {
		blockedByExisting := prevErr == nil && existingGen == item.SourceGeneration && existingSummaryRev > 0
		if blockedByExisting || blockedByTurnSum {
			matched, authTurn, authRev, aerr := lookupZeroRevSummary()
			if aerr != nil {
				return aerr
			}
			if matched && authRev > 0 {
				item.SummaryRevision = authRev
				if item.TurnID == "" && authTurn != "" {
					item.TurnID = authTurn
				}
			} else if matched && blockedByExisting && authTurn != "" && existingTurnID == "" {
				if item.TurnID == "" {
					item.TurnID = authTurn
				}
			} else if matched && blockedByExisting && authTurn != "" && existingTurnID != "" && authTurn != existingTurnID {
				assetRaw, merr := json.Marshal(item.Asset)
				if merr != nil {
					return merr
				}
				if perr := parkTurnImageCandidate(ctx, tx, item.Ref, authTurn, item.Asset.ID, item.SourceGeneration, digest, assetRaw, boundCWD, authRev, cleanSessCWD); perr != nil {
					return perr
				}
				return tx.Commit(ctx)
			} else if blockedByExisting && !blockedByTurnSum && item.TurnID != "" && existingTurnID != item.TurnID && digest != "" {
				var turnPrunedGen, turnPrunedRev int64
				if perr := tx.QueryRow(ctx, `SELECT COALESCE(MAX(source_generation), -1),
					COALESCE(MAX(CASE WHEN source_generation = $6 THEN summary_revision ELSE 0 END), 0)
					FROM turn_image_pruned
					WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4 AND turn_id=$5`,
					item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID, item.Asset.ID, item.TurnID, item.SourceGeneration).Scan(&turnPrunedGen, &turnPrunedRev); perr != nil {
					return perr
				}
				if turnPrunedGen > item.SourceGeneration || (turnPrunedGen == item.SourceGeneration && turnPrunedRev > 0) {
					return nil
				}
				assetRaw, merr := json.Marshal(item.Asset)
				if merr != nil {
					return merr
				}
				if perr := parkTurnImageCandidate(ctx, tx, item.Ref, item.TurnID, item.Asset.ID, item.SourceGeneration, digest, assetRaw, boundCWD, 0, cleanSessCWD); perr != nil {
					return perr
				}
				return tx.Commit(ctx)
			} else {
				return nil
			}
		}
	}
	var prunedGen, prunedRev int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(source_generation), -1),
		COALESCE(MAX(CASE WHEN source_generation = $6 THEN summary_revision ELSE 0 END), 0)
		FROM turn_image_pruned
		WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4 AND ($5='' OR turn_id=$5)`,
		item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID, item.Asset.ID, item.TurnID, item.SourceGeneration).Scan(&prunedGen, &prunedRev); err != nil {
		return err
	}
	if prunedGen >= item.SourceGeneration {
		if origSummaryRev > 0 && item.SummaryRevision > 0 && prunedGen == item.SourceGeneration && prunedRev >= item.SummaryRevision {
			return &store.StaleSummaryRevisionError{CurrentRevision: prunedRev}
		}
		if prunedGen == item.SourceGeneration && digest != "" {
			// If any matching same-generation turn summary ALREADY declares this
			// attachment ready with this exact digest (out-of-order summary
			// before image upload, or a surviving turn when TurnID is empty and
			// another turn has a prune tombstone), allow writing straight to
			// turn_images; otherwise park keyed by digest so stale replays never
			// overwrite turn_images.
			var authorized bool
			if origSummaryRev == 0 {
				matched, authTurn, authRev, aerr := lookupZeroRevSummary()
				if aerr != nil {
					return aerr
				}
				authorized = matched
				if authorized {
					if item.SummaryRevision == 0 && authRev > 0 {
						item.SummaryRevision = authRev
					}
					if item.TurnID == "" && authTurn != "" {
						item.TurnID = authTurn
					}
				}
			} else {
				probe, merr := json.Marshal([]struct {
					ID      string `json:"id"`
					Status  string `json:"status"`
					Version string `json:"version"`
				}{{ID: item.Asset.ID, Status: "ready", Version: digest}})
				if merr != nil {
					return merr
				}
				var authTurn string
				var authRev int64
				serr := tx.QueryRow(ctx, `SELECT r.turn_id, r.summary_revision FROM turn_result_summaries r
					WHERE r.machine=$1 AND r.engine=$2 AND r.native_id=$3
					  AND ($4='' OR r.turn_id=$4)
					  AND r.source_generation=$5
					  AND r.body->'images' @> $6::jsonb
					ORDER BY r.summary_revision DESC, r.turn_id DESC
					LIMIT 1`,
					item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID, item.TurnID, item.SourceGeneration, probe).Scan(&authTurn, &authRev)
				if serr != nil && !errors.Is(serr, pgx.ErrNoRows) {
					return serr
				}
				authorized = serr == nil
				if authorized && item.TurnID == "" && authTurn != "" {
					item.TurnID = authTurn
					item.SummaryRevision = authRev
					tombstoneAuthorized = true
				}
			}
			if !authorized {
				asset, err := json.Marshal(item.Asset)
				if err != nil {
					return err
				}
				boundCWDs := []string{}
				if boundCWD != "" {
					boundCWDs = []string{boundCWD}
				}
				parkCandRev := item.SummaryRevision
				if item.TurnID == "" {
					parkCandRev = 0
				}
				if _, err := tx.Exec(ctx, `INSERT INTO turn_image_pruned_candidates(machine,engine,native_id,turn_id,id,source_generation,digest,asset,bound_cwd,bound_cwds,summary_revision)
					SELECT machine,engine,native_id,turn_id,id,source_generation,$6,$7,$8,$10,$12
					FROM turn_image_pruned
					WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4 AND ($5='' OR turn_id=$5)
					  AND source_generation = $9
					ON CONFLICT (machine,engine,native_id,turn_id,id,source_generation,digest)
					DO UPDATE SET
						asset = EXCLUDED.asset,
						summary_revision = GREATEST(turn_image_pruned_candidates.summary_revision, EXCLUDED.summary_revision),
						bound_cwd = CASE
							WHEN EXCLUDED.bound_cwd = $11 AND $11 <> '' THEN EXCLUDED.bound_cwd
							WHEN turn_image_pruned_candidates.bound_cwd = $11 AND $11 <> '' THEN turn_image_pruned_candidates.bound_cwd
							WHEN turn_image_pruned_candidates.bound_cwd = '' AND EXCLUDED.bound_cwd <> '' THEN EXCLUDED.bound_cwd
							ELSE turn_image_pruned_candidates.bound_cwd
						END,
						bound_cwds = ARRAY(
							SELECT DISTINCT x
							FROM unnest(
								turn_image_pruned_candidates.bound_cwds
								|| CASE WHEN turn_image_pruned_candidates.bound_cwd <> '' THEN ARRAY[turn_image_pruned_candidates.bound_cwd] ELSE '{}'::text[] END
								|| EXCLUDED.bound_cwds
							) AS x
							WHERE x <> ''
						)`,
					item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID, item.Asset.ID, item.TurnID,
					digest, asset, boundCWD, item.SourceGeneration, boundCWDs, cleanSessCWD, parkCandRev); err != nil {
					return err
				}
				return tx.Commit(ctx)
			}
		} else {
			return nil
		}
	}
	asset, err := json.Marshal(item.Asset)
	if err != nil {
		return err
	}
	// Lazily load and validate the existing blob only when needed (missing
	// placeholder preservation or cross-CWD staging conflict), avoiding multi-MB
	// blob reads on normal same-CWD image uploads and retries.
	existingValidChecked := false
	hasExistingValidBlob := false
	checkExistingValidBlob := func() (bool, error) {
		if existingValidChecked {
			return hasExistingValidBlob, nil
		}
		existingValidChecked = true
		if prevErr != nil || existingDigest == "" {
			return false, nil
		}
		if digest != "" && existingDigest == digest {
			hasExistingValidBlob = true
			return true, nil
		}
		var existingData []byte
		if err := tx.QueryRow(ctx, `SELECT data FROM turn_image_blobs WHERE digest=$1`, existingDigest).Scan(&existingData); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
		if _, validErr := turnresult.ImageType(existingData); validErr == nil {
			hasExistingValidBlob = true
		}
		return hasExistingValidBlob, nil
	}
	checkActiveSlot := func() (bool, error) {
		if prevErr != nil {
			return false, nil
		}
		if existingDigest == "" {
			return existingBoundCWD != "", nil
		}
		return checkExistingValidBlob()
	}
	if digest != "" {
		// Stage uploads tagged with a different working directory than the
		// active session when either (a) the upload targets a future generation
		// or (b) the attachment slot already belongs to another active CWD (a
		// valid ready image or a CWD-bound missing tombstone, never a corrupt
		// legacy blob awaiting repair).
		shouldStage := false
		if boundCWD != "" && cleanSessCWD != "" && boundCWD != cleanSessCWD {
			if item.SourceGeneration > sessGen {
				shouldStage = true
			} else if prevErr == nil && existingBoundCWD != boundCWD {
				var err error
				shouldStage, err = checkActiveSlot()
				if err != nil {
					return err
				}
			}
		}
		if shouldStage {
			var stagedGen, stagedRev int64
			var stagedTurnID, stagedDigest string
			var stagedAsset []byte
			stErr := tx.QueryRow(ctx, `SELECT source_generation, summary_revision, turn_id, COALESCE(digest,''), asset FROM turn_image_cwd_staging
				WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4 AND bound_cwd=$5`,
				item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID, item.Asset.ID, boundCWD).Scan(&stagedGen, &stagedRev, &stagedTurnID, &stagedDigest, &stagedAsset)
			if stErr == nil {
				if stagedGen == item.SourceGeneration && item.SummaryRevision == 0 && stagedRev > 0 {
					matched, authTurn, authRev, aerr := lookupZeroRevSummary()
					if aerr != nil {
						return aerr
					}
					if matched && authRev > 0 {
						item.SummaryRevision = authRev
						if item.TurnID == "" && authTurn != "" {
							item.TurnID = authTurn
						}
					} else if matched && authTurn != "" && stagedTurnID == "" {
						if item.TurnID == "" {
							item.TurnID = authTurn
						}
					} else if matched && authTurn != "" && stagedTurnID != "" && authTurn != stagedTurnID {
						if perr := parkTurnImageCandidate(ctx, tx, item.Ref, authTurn, item.Asset.ID, item.SourceGeneration, digest, asset, boundCWD, authRev, cleanSessCWD); perr != nil {
							return perr
						}
						return tx.Commit(ctx)
					} else if !blockedByTurnSum && item.TurnID != "" && stagedTurnID != item.TurnID && !(prunedGen == item.SourceGeneration && prunedRev > 0) {
						if perr := parkTurnImageCandidate(ctx, tx, item.Ref, item.TurnID, item.Asset.ID, item.SourceGeneration, digest, asset, boundCWD, 0, cleanSessCWD); perr != nil {
							return perr
						}
						return tx.Commit(ctx)
					} else {
						return nil
					}
				}
				sameTurn := item.TurnID == stagedTurnID
				if stagedGen == item.SourceGeneration {
					if origSummaryRev == 0 && !sameTurn && stagedTurnID != "" && item.TurnID != "" &&
						(item.SummaryRevision < stagedRev || (stagedRev > 0 && item.SummaryRevision == stagedRev && item.TurnID < stagedTurnID)) {
						if zeroRevMatched {
							if perr := parkTurnImageCandidate(ctx, tx, item.Ref, item.TurnID, item.Asset.ID, item.SourceGeneration, digest, asset, boundCWD, item.SummaryRevision, cleanSessCWD); perr != nil {
								return perr
							}
							return tx.Commit(ctx)
						}
						return nil
					}
					if item.SummaryRevision < stagedRev {
						if origSummaryRev == 0 {
							if !(stagedTurnID == "" && item.TurnID != "" && zeroRevMatched) {
								return nil
							}
						} else if tombstoneAuthorized {
							if sameTurn {
								return nil
							}
							if item.SummaryRevision == 0 {
								if stagedTurnID != "" {
									if perr := parkTurnImageCandidate(ctx, tx, item.Ref, item.TurnID, item.Asset.ID, item.SourceGeneration, digest, asset, boundCWD, 0, cleanSessCWD); perr != nil {
										return perr
									}
									return tx.Commit(ctx)
								}
							}
						} else if item.SummaryRevision > 0 {
							if sameTurn || item.TurnID == "" {
								return &store.StaleSummaryRevisionError{CurrentRevision: stagedRev}
							}
						} else {
							return nil
						}
					}
				}
				if stagedGen <= item.SourceGeneration && stagedDigest != "" {
					if perr := parkDisplacedTurnImage(ctx, tx, item.Ref, item.TurnID, stagedTurnID, item.Asset.ID, stagedGen, stagedDigest, digest, stagedAsset, boundCWD, stagedRev, cleanSessCWD); perr != nil {
						return perr
					}
				}
			} else if !errors.Is(stErr, pgx.ErrNoRows) {
				return stErr
			}
			_, err = tx.Exec(ctx, `INSERT INTO turn_image_cwd_staging(machine,engine,native_id,id,bound_cwd,turn_id,asset,digest,source_generation,summary_revision)
				VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
				ON CONFLICT (machine,engine,native_id,id,bound_cwd)
				DO UPDATE SET
					turn_id=CASE WHEN EXCLUDED.source_generation > turn_image_cwd_staging.source_generation THEN EXCLUDED.turn_id
					             WHEN EXCLUDED.turn_id='' THEN CASE
					                 WHEN turn_image_cwd_staging.digest IS NULL OR turn_image_cwd_staging.digest = EXCLUDED.digest THEN turn_image_cwd_staging.turn_id
					                 ELSE ''
					             END
					             ELSE EXCLUDED.turn_id END,
					asset=EXCLUDED.asset,
					digest=EXCLUDED.digest,
					source_generation=EXCLUDED.source_generation,
					summary_revision=CASE
						WHEN EXCLUDED.source_generation > turn_image_cwd_staging.source_generation THEN EXCLUDED.summary_revision
						WHEN EXCLUDED.turn_id = '' AND turn_image_cwd_staging.turn_id <> '' AND (turn_image_cwd_staging.digest IS NULL OR turn_image_cwd_staging.digest = EXCLUDED.digest) THEN turn_image_cwd_staging.summary_revision
						WHEN EXCLUDED.turn_id <> '' AND turn_image_cwd_staging.turn_id <> EXCLUDED.turn_id THEN EXCLUDED.summary_revision
						ELSE GREATEST(turn_image_cwd_staging.summary_revision, EXCLUDED.summary_revision)
					END
				WHERE EXCLUDED.source_generation > turn_image_cwd_staging.source_generation
				   OR (EXCLUDED.source_generation = turn_image_cwd_staging.source_generation
				       AND (
				           EXCLUDED.summary_revision >= turn_image_cwd_staging.summary_revision
				           OR (EXCLUDED.turn_id <> '' AND turn_image_cwd_staging.turn_id = '')
				           OR (EXCLUDED.turn_id <> '' AND turn_image_cwd_staging.turn_id <> EXCLUDED.turn_id AND EXCLUDED.summary_revision > 0)
				       ))`,
				item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID, item.Asset.ID, boundCWD, item.TurnID, asset, digest, item.SourceGeneration, item.SummaryRevision)
			if err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
		if prevErr == nil && existingGen == item.SourceGeneration {
			sameTurn := item.TurnID == existingTurnID
			if origSummaryRev == 0 && !sameTurn && existingTurnID != "" && item.TurnID != "" &&
				(item.SummaryRevision < existingSummaryRev || (existingSummaryRev > 0 && item.SummaryRevision == existingSummaryRev && item.TurnID < existingTurnID)) {
				if zeroRevMatched {
					if perr := parkTurnImageCandidate(ctx, tx, item.Ref, item.TurnID, item.Asset.ID, item.SourceGeneration, digest, asset, boundCWD, item.SummaryRevision, cleanSessCWD); perr != nil {
						return perr
					}
					return tx.Commit(ctx)
				}
				return nil
			}
			if item.SummaryRevision < existingSummaryRev {
				if origSummaryRev == 0 {
					if !(existingTurnID == "" && item.TurnID != "" && zeroRevMatched) {
						return nil
					}
				} else if tombstoneAuthorized {
					if sameTurn {
						return nil
					}
					if item.SummaryRevision == 0 {
						if existingTurnID != "" {
							if perr := parkTurnImageCandidate(ctx, tx, item.Ref, item.TurnID, item.Asset.ID, item.SourceGeneration, digest, asset, boundCWD, 0, cleanSessCWD); perr != nil {
								return perr
							}
							return tx.Commit(ctx)
						}
					}
				} else if item.SummaryRevision > 0 {
					if sameTurn || item.TurnID == "" {
						return &store.StaleSummaryRevisionError{CurrentRevision: existingSummaryRev}
					}
				} else {
					return nil
				}
			}
		}
		// If this upload displaces another turn's active image (even with
		// identical bytes) OR replaces bytes still referenced by another turn's
		// ready summary, park the displaced row into candidates so it stays
		// readable offline.
		if prevErr == nil && existingGen <= item.SourceGeneration && existingDigest != "" {
			if perr := parkDisplacedTurnImage(ctx, tx, item.Ref, item.TurnID, existingTurnID, item.Asset.ID, existingGen, existingDigest, digest, existingAsset, existingBoundCWD, existingSummaryRev, cleanSessCWD); perr != nil {
				return perr
			}
		}
		// Ready image bytes (validated by gateway ingest) replace any existing
		// missing, corrupt, or previous image for the same occurrence ID unless
		// a newer source_generation already owns this attachment slot.
		tag, uerr := tx.Exec(ctx, `INSERT INTO turn_images(machine,engine,native_id,id,turn_id,asset,digest,source_generation,bound_cwd,summary_revision)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT (machine,engine,native_id,id)
			DO UPDATE SET
				turn_id=CASE WHEN EXCLUDED.source_generation > turn_images.source_generation THEN EXCLUDED.turn_id
				             WHEN EXCLUDED.turn_id='' THEN CASE
				                 WHEN turn_images.digest IS NULL OR turn_images.digest = EXCLUDED.digest THEN turn_images.turn_id
				                 ELSE ''
				             END
				             ELSE EXCLUDED.turn_id END,
				asset=EXCLUDED.asset,
				digest=EXCLUDED.digest,
				source_generation=EXCLUDED.source_generation,
				bound_cwd=CASE
					WHEN EXCLUDED.bound_cwd <> '' THEN EXCLUDED.bound_cwd
					WHEN turn_images.source_generation = EXCLUDED.source_generation AND turn_images.digest = EXCLUDED.digest AND turn_images.bound_cwd <> '' THEN turn_images.bound_cwd
					ELSE ''
				END,
				summary_revision=CASE
					WHEN EXCLUDED.source_generation > turn_images.source_generation THEN EXCLUDED.summary_revision
					WHEN EXCLUDED.turn_id = '' AND turn_images.turn_id <> '' AND (turn_images.digest IS NULL OR turn_images.digest = EXCLUDED.digest) THEN turn_images.summary_revision
					WHEN EXCLUDED.turn_id <> '' AND turn_images.turn_id <> EXCLUDED.turn_id THEN EXCLUDED.summary_revision
					ELSE GREATEST(turn_images.summary_revision, EXCLUDED.summary_revision)
				END
			WHERE EXCLUDED.source_generation > turn_images.source_generation
			   OR (EXCLUDED.source_generation = turn_images.source_generation
			       AND (
			           EXCLUDED.summary_revision >= turn_images.summary_revision
			           OR (EXCLUDED.turn_id <> '' AND turn_images.turn_id = '')
			           OR (EXCLUDED.turn_id <> '' AND turn_images.turn_id <> EXCLUDED.turn_id AND EXCLUDED.summary_revision > 0)
			       ))`,
			item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID, item.Asset.ID, item.TurnID, asset, digest, item.SourceGeneration, boundCWD, item.SummaryRevision)
		err = uerr
		if err == nil && tag.RowsAffected() > 0 && boundCWD != "" {
			var stTurnID, stDigest string
			var stAsset []byte
			var stGen, stRev int64
			derr := tx.QueryRow(ctx, `DELETE FROM turn_image_cwd_staging
				WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4 AND bound_cwd=$5
				  AND (source_generation < $6
				       OR (source_generation = $6
				           AND ($7::bigint = 0 OR summary_revision <= $7
				                OR ($8 <> '' AND turn_id <> $8))))
				RETURNING turn_id, COALESCE(digest,''), asset, source_generation, summary_revision`,
				item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID, item.Asset.ID, boundCWD, item.SourceGeneration, item.SummaryRevision, item.TurnID).
				Scan(&stTurnID, &stDigest, &stAsset, &stGen, &stRev)
			if derr == nil && stDigest != "" {
				err = parkDisplacedTurnImage(ctx, tx, item.Ref, item.TurnID, stTurnID, item.Asset.ID, stGen, stDigest, digest, stAsset, boundCWD, stRev, cleanSessCWD)
			} else if derr != nil && !errors.Is(derr, pgx.ErrNoRows) {
				err = derr
			}
		}
	} else {
		if boundCWD != "" && cleanSessCWD != "" && boundCWD != cleanSessCWD && prevErr == nil && existingBoundCWD != boundCWD {
			active, err := checkActiveSlot()
			if err != nil {
				return err
			}
			if active {
				return tx.Commit(ctx)
			}
		}
		// Preserve already-uploaded valid ready bytes without bumping their
		// source_generation so a subsequent higher-gen WriteBatch replacing
		// the event with different content can identify and downgrade them,
		// while a same-content rebase preserves the gateway-only copy.
		validBlob, err := checkExistingValidBlob()
		if err != nil {
			return err
		}
		if validBlob {
			if item.SourceGeneration == existingGen && item.TurnID != "" {
				if _, err = tx.Exec(ctx, `UPDATE turn_images SET turn_id=CASE WHEN turn_id='' THEN $5 ELSE turn_id END
					WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4`,
					item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID, item.Asset.ID, item.TurnID); err != nil {
					return err
				}
			}
			return tx.Commit(ctx)
		}
		_, err = tx.Exec(ctx, `INSERT INTO turn_images(machine,engine,native_id,id,turn_id,asset,digest,source_generation,bound_cwd,summary_revision)
			VALUES($1,$2,$3,$4,$5,$6,NULL,$7,$8,$9) ON CONFLICT (machine,engine,native_id,id)
			DO UPDATE SET
				turn_id=CASE WHEN EXCLUDED.source_generation > turn_images.source_generation THEN EXCLUDED.turn_id
				             WHEN EXCLUDED.turn_id='' THEN CASE
				                 WHEN turn_images.digest IS NULL OR turn_images.digest = EXCLUDED.digest THEN turn_images.turn_id
				                 ELSE ''
				             END
				             ELSE EXCLUDED.turn_id END,
				asset=EXCLUDED.asset,
				digest=NULL,
				bound_cwd=CASE
					WHEN EXCLUDED.bound_cwd <> '' THEN EXCLUDED.bound_cwd
					WHEN turn_images.source_generation = EXCLUDED.source_generation AND turn_images.bound_cwd <> '' THEN turn_images.bound_cwd
					ELSE ''
				END,
				source_generation=EXCLUDED.source_generation,
				summary_revision=CASE
					WHEN EXCLUDED.source_generation > turn_images.source_generation THEN EXCLUDED.summary_revision
					ELSE GREATEST(turn_images.summary_revision, EXCLUDED.summary_revision)
				END
			WHERE EXCLUDED.source_generation > turn_images.source_generation
			   OR (EXCLUDED.source_generation = turn_images.source_generation
			       AND EXCLUDED.summary_revision >= turn_images.summary_revision)`,
			item.Ref.Machine, item.Ref.Engine, item.Ref.NativeID, item.Asset.ID, item.TurnID, asset, item.SourceGeneration, boundCWD, item.SummaryRevision)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) GetTurnImage(ctx context.Context, ref store.Ref, id string) (store.TurnImage, error) {
	item := store.TurnImage{Ref: ref}
	var asset []byte
	err := s.pool.QueryRow(ctx, `SELECT i.turn_id,i.asset,COALESCE(b.data,''::bytea),i.source_generation FROM turn_images i
		LEFT JOIN turn_image_blobs b ON b.digest=i.digest
		WHERE i.machine=$1 AND i.engine=$2 AND i.native_id=$3 AND i.id=$4
		AND NOT EXISTS (
			SELECT 1 FROM sessions s
			WHERE s.machine=i.machine AND s.engine=i.engine AND s.native_id=i.native_id AND s.owner<>''
		)`,
		ref.Machine, ref.Engine, ref.NativeID, id).Scan(&item.TurnID, &asset, &item.Data, &item.SourceGeneration)
	if errors.Is(err, pgx.ErrNoRows) {
		return item, turnresult.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(asset, &item.Asset)
	}
	return item, err
}

func (s *Store) PutTurnSummary(ctx context.Context, ref store.Ref, turn string, result turnresult.Reply) error {
	return s.PutTurnSummaryAt(ctx, ref, turn, result, 0)
}

func (s *Store) PutTurnSummaryAt(ctx context.Context, ref store.Ref, turn string, result turnresult.Reply, sourceGeneration int64) error {
	summaryRev := result.Revision
	result.Revision = 0
	body, err := json.Marshal(result)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 7501002)), set_config('oneagent.summary_writer', 'v2', true)`, ref.String()); err != nil {
		return err
	}
	var floor int64
	if err := tx.QueryRow(ctx, `SELECT min_generation FROM session_generation_floors
		WHERE machine=$1 AND engine=$2 AND native_id=$3`,
		ref.Machine, ref.Engine, ref.NativeID).Scan(&floor); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var sessGen int64
	var sessOwner, sessCWD string
	sessErr := tx.QueryRow(ctx, `SELECT source_generation, owner, cwd FROM sessions
		WHERE machine=$1 AND engine=$2 AND native_id=$3`,
		ref.Machine, ref.Engine, ref.NativeID).Scan(&sessGen, &sessOwner, &sessCWD)
	if sessErr != nil && !errors.Is(sessErr, pgx.ErrNoRows) {
		return sessErr
	}
	var sumGen, sumRev int64
	var oldSumBody []byte
	sumErr := tx.QueryRow(ctx, `SELECT source_generation, summary_revision, body FROM turn_result_summaries
		WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4`,
		ref.Machine, ref.Engine, ref.NativeID, turn).Scan(&sumGen, &sumRev, &oldSumBody)
	if sumErr != nil && !errors.Is(sumErr, pgx.ErrNoRows) {
		return sumErr
	}
	remoteGen := floor
	if sessErr == nil && sessGen > remoteGen {
		remoteGen = sessGen
	}
	if sumErr == nil && sumGen > remoteGen {
		remoteGen = sumGen
	}
	if sourceGeneration < remoteGen {
		return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: sessOwner, OwnerKnown: sessErr == nil}
	}
	if sessErr == nil && sessOwner != "" && sourceGeneration <= sessGen {
		return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: sessOwner, OwnerKnown: true}
	}
	if sumErr == nil && sumGen == sourceGeneration && sumRev > 0 && summaryRev < sumRev {
		return &store.StaleSummaryRevisionError{CurrentRevision: sumRev}
	}
	var existingSummary turnresult.Reply
	hasExistingSummary := false
	if sumErr == nil && sourceGeneration >= sumGen && len(oldSumBody) > 0 {
		hasExistingSummary = json.Unmarshal(oldSumBody, &existingSummary) == nil
	}
	finalResult := result
	finalImages := result.Images
	if hasExistingSummary && len(result.Images) > 0 {
		var checkIDs []string
		for _, a := range result.Images {
			if a.ID != "" && a.Status != "ready" {
				checkIDs = append(checkIDs, a.ID)
			}
		}
		if len(checkIDs) > 0 {
			readyCache := map[string]bool{}
			rows, qerr := tx.Query(ctx, `SELECT i.id, b.data FROM turn_images i
				JOIN turn_image_blobs b ON b.digest = i.digest
				WHERE i.machine = $1 AND i.engine = $2 AND i.native_id = $3 AND i.id = ANY($4)`,
				ref.Machine, ref.Engine, ref.NativeID, checkIDs)
			if qerr != nil {
				return qerr
			}
			for rows.Next() {
				var id string
				var data []byte
				if serr := rows.Scan(&id, &data); serr != nil {
					rows.Close()
					return serr
				}
				if _, verr := turnresult.ImageType(data); verr == nil {
					readyCache[id] = true
				}
			}
			if rerr := rows.Err(); rerr != nil {
				rows.Close()
				return rerr
			}
			rows.Close()
			if len(readyCache) > 0 {
				finalResult = store.MergeSummaryImages(existingSummary, result, func(id string) bool { return readyCache[id] })
				finalResult.Revision = 0
				finalImages = finalResult.Images
				body, err = json.Marshal(finalResult)
				if err != nil {
					return err
				}
			}
		}
	}
	notifyChange := !hasExistingSummary || sourceGeneration > sumGen || !reflect.DeepEqual(existingSummary, finalResult)
	if _, err = tx.Exec(ctx, `WITH changed AS (
		INSERT INTO turn_result_summaries(machine,engine,native_id,turn_id,body,source_generation,summary_revision)
			VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (machine,engine,native_id,turn_id)
			DO UPDATE SET
				body=EXCLUDED.body,
				source_generation=EXCLUDED.source_generation,
				summary_revision=CASE
					WHEN EXCLUDED.source_generation > turn_result_summaries.source_generation THEN EXCLUDED.summary_revision
					ELSE GREATEST(turn_result_summaries.summary_revision, EXCLUDED.summary_revision)
				END
			WHERE EXCLUDED.source_generation > turn_result_summaries.source_generation
			   OR (EXCLUDED.source_generation = turn_result_summaries.source_generation
			       AND (turn_result_summaries.summary_revision = 0 OR EXCLUDED.summary_revision >= turn_result_summaries.summary_revision))
			RETURNING 1
	)
	SELECT `+streamNotification("'results'", "$8::text")+` FROM changed WHERE $9`,
		ref.Machine, ref.Engine, ref.NativeID, turn, body, sourceGeneration, summaryRev, ref.String(), notifyChange); err != nil {
		return err
	}
	readyIDs := make([]string, 0, len(finalImages))
	finalByID := make(map[string]turnresult.Asset, len(finalImages))
	for _, img := range finalImages {
		if img.ID != "" {
			if prev, seen := finalByID[img.ID]; !seen || (prev.Status != "ready" && img.Status == "ready") {
				finalByID[img.ID] = img
			}
		}
	}
	for id, img := range finalByID {
		if img.Status == "ready" {
			readyIDs = append(readyIDs, id)
		}
	}
	cleanSessCWD := ""
	if sessErr == nil && sessCWD != "" {
		cleanSessCWD = filepath.Clean(sessCWD)
	}
	// Drop strictly older-generation tombstones and candidates now that this
	// turn summary has advanced past them. Keep same-generation tombstones
	// active so late same-gen replays of older pruned versions can never
	// overwrite a newly restored version in turn_images, and never discard
	// same-gen parked candidates on missing/empty summaries so a delayed
	// missing summary cannot drop an already-uploaded newer candidate.
	if sourceGeneration > 0 {
		allFinalIDs := make([]string, 0, len(finalByID))
		for id := range finalByID {
			allFinalIDs = append(allFinalIDs, id)
		}
		if _, derr := tx.Exec(ctx, `DELETE FROM turn_image_pruned_candidates c
			WHERE c.machine=$1 AND c.engine=$2 AND c.native_id=$3 AND c.turn_id=$4
			  AND c.source_generation < $5
			  AND NOT EXISTS (
			      SELECT 1 FROM turn_result_summaries other
			      WHERE other.machine = c.machine
			        AND other.engine = c.engine
			        AND other.native_id = c.native_id
			        AND other.body->'images' @> jsonb_build_array(jsonb_build_object('id', c.id, 'status', 'ready', 'version', c.digest))
			  )`,
			ref.Machine, ref.Engine, ref.NativeID, turn, sourceGeneration); derr != nil {
			return derr
		}
		if len(allFinalIDs) > 0 {
			if _, derr := tx.Exec(ctx, `DELETE FROM turn_image_pruned
				WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4
				  AND source_generation < $5
				  AND id = ANY($6::text[])`,
				ref.Machine, ref.Engine, ref.NativeID, turn, sourceGeneration, allFinalIDs); derr != nil {
				return derr
			}
		}
	}
	if len(readyIDs) > 0 {
		// Claim attribution on any unattributed (turn_id='') same-generation
		// active or staged rows whose digest matches this turn's ready summary
		// so a subsequent cross-turn overwrite preserves this turn's version.
		for _, id := range readyIDs {
			img := finalByID[id]
			if img.Version == "" {
				continue
			}
			if _, uerr := tx.Exec(ctx, `UPDATE turn_images
				SET turn_id=$5, summary_revision=$7
				WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4
				  AND turn_id='' AND source_generation=$6 AND digest=$8`,
				ref.Machine, ref.Engine, ref.NativeID, id, turn, sourceGeneration, summaryRev, img.Version); uerr != nil {
				return uerr
			}
			if _, uerr := tx.Exec(ctx, `UPDATE turn_image_cwd_staging
				SET turn_id=$5, summary_revision=$7
				WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4
				  AND turn_id='' AND source_generation=$6 AND digest=$8`,
				ref.Machine, ref.Engine, ref.NativeID, id, turn, sourceGeneration, summaryRev, img.Version); uerr != nil {
				return uerr
			}
			// Claim any unattributed (turn_id='') candidate matching this turn's
			// ready summary digest so it promotes cleanly and no longer looks
			// unattributed to other turns' removal checks (adopting this turn's
			// summary_revision rather than any unattributed revision).
			if _, uerr := tx.Exec(ctx, `INSERT INTO turn_image_pruned_candidates(machine,engine,native_id,turn_id,id,source_generation,digest,asset,bound_cwd,bound_cwds,summary_revision)
				SELECT machine,engine,native_id,$5,id,source_generation,digest,asset,bound_cwd,bound_cwds,$7
				FROM turn_image_pruned_candidates
				WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id='' AND id=$4 AND source_generation=$6 AND digest=$8
				ON CONFLICT (machine,engine,native_id,turn_id,id,source_generation,digest)
				DO UPDATE SET
					asset = EXCLUDED.asset,
					summary_revision = GREATEST(turn_image_pruned_candidates.summary_revision, EXCLUDED.summary_revision),
					bound_cwd = CASE
						WHEN EXCLUDED.bound_cwd = $9 AND $9 <> '' THEN EXCLUDED.bound_cwd
						WHEN turn_image_pruned_candidates.bound_cwd = $9 AND $9 <> '' THEN turn_image_pruned_candidates.bound_cwd
						WHEN turn_image_pruned_candidates.bound_cwd = '' AND EXCLUDED.bound_cwd <> '' THEN EXCLUDED.bound_cwd
						ELSE turn_image_pruned_candidates.bound_cwd
					END,
					bound_cwds = ARRAY(
						SELECT DISTINCT x
						FROM unnest(
							turn_image_pruned_candidates.bound_cwds
							|| CASE WHEN turn_image_pruned_candidates.bound_cwd <> '' THEN ARRAY[turn_image_pruned_candidates.bound_cwd] ELSE '{}'::text[] END
							|| EXCLUDED.bound_cwds
						) AS x
						WHERE x <> ''
					)`,
				ref.Machine, ref.Engine, ref.NativeID, id, turn, sourceGeneration, summaryRev, img.Version, cleanSessCWD); uerr != nil {
				return uerr
			}
			if _, uerr := tx.Exec(ctx, `DELETE FROM turn_image_pruned_candidates
				WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id='' AND id=$4 AND source_generation=$5 AND digest=$6`,
				ref.Machine, ref.Engine, ref.NativeID, id, sourceGeneration, img.Version); uerr != nil {
				return uerr
			}
		}
		var prunedReadyIDs []string
		pRows, perr := tx.Query(ctx, `SELECT id FROM turn_image_pruned
			WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4
			  AND id = ANY($5::text[]) AND source_generation = $6`,
			ref.Machine, ref.Engine, ref.NativeID, turn, readyIDs, sourceGeneration)
		if perr != nil {
			return perr
		}
		for pRows.Next() {
			var id string
			if serr := pRows.Scan(&id); serr != nil {
				pRows.Close()
				return serr
			}
			prunedReadyIDs = append(prunedReadyIDs, id)
		}
		if perr = pRows.Err(); perr != nil {
			pRows.Close()
			return perr
		}
		pRows.Close()
		type prunedCandidate struct {
			id        string
			digest    string
			asset     []byte
			boundCWD  string
			boundCWDs []string
			rev       int64
			fromOld   bool
		}
		byID := map[string][]prunedCandidate{}
		candIDs := make([]string, 0, len(readyIDs))
		seenCandID := map[string]struct{}{}
		cRows, cerr := tx.Query(ctx, `SELECT id, digest, asset, bound_cwd, bound_cwds, summary_revision FROM turn_image_pruned_candidates
			WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4
			  AND id = ANY($5::text[]) AND source_generation = $6`,
			ref.Machine, ref.Engine, ref.NativeID, turn, readyIDs, sourceGeneration)
		if cerr != nil {
			return cerr
		}
		for cRows.Next() {
			var c prunedCandidate
			if serr := cRows.Scan(&c.id, &c.digest, &c.asset, &c.boundCWD, &c.boundCWDs, &c.rev); serr != nil {
				cRows.Close()
				return serr
			}
			byID[c.id] = append(byID[c.id], c)
			if _, seen := seenCandID[c.id]; !seen {
				seenCandID[c.id] = struct{}{}
				candIDs = append(candIDs, c.id)
			}
		}
		if cerr = cRows.Err(); cerr != nil {
			cRows.Close()
			return cerr
		}
		cRows.Close()
		if s.hasLegacyPrunedPending && len(prunedReadyIDs) > 0 {
			// During rolling upgrades, still-running Round 57 replicas may
			// continue parking candidates into turn_image_pruned.pending_*
			// after startup migration has already completed. Read them live
			// alongside turn_image_pruned_candidates.
			lRows, lerr := tx.Query(ctx, `SELECT id, pending_digest, pending_asset, COALESCE(pending_bound_cwd, '')
				FROM turn_image_pruned
				WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4
				  AND id = ANY($5::text[]) AND source_generation = $6
				  AND pending_digest IS NOT NULL AND pending_digest <> ''
				  AND pending_asset IS NOT NULL`,
				ref.Machine, ref.Engine, ref.NativeID, turn, prunedReadyIDs, sourceGeneration)
			if lerr != nil {
				return lerr
			}
			for lRows.Next() {
				var c prunedCandidate
				if serr := lRows.Scan(&c.id, &c.digest, &c.asset, &c.boundCWD); serr != nil {
					lRows.Close()
					return serr
				}
				c.fromOld = true
				if c.boundCWD != "" {
					c.boundCWDs = []string{c.boundCWD}
				}
				merged := false
				for i := range byID[c.id] {
					if byID[c.id][i].digest == c.digest {
						byID[c.id][i].fromOld = true
						if c.boundCWD != "" && !slices.Contains(byID[c.id][i].boundCWDs, c.boundCWD) {
							byID[c.id][i].boundCWDs = append(byID[c.id][i].boundCWDs, c.boundCWD)
						}
						if byID[c.id][i].boundCWD == "" && c.boundCWD != "" {
							byID[c.id][i].boundCWD = c.boundCWD
						}
						merged = true
						break
					}
				}
				if !merged {
					byID[c.id] = append(byID[c.id], c)
					if _, seen := seenCandID[c.id]; !seen {
						seenCandID[c.id] = struct{}{}
						candIDs = append(candIDs, c.id)
					}
				}
			}
			if lerr = lRows.Err(); lerr != nil {
				lRows.Close()
				return lerr
			}
			lRows.Close()
		}
		if len(candIDs) > 0 || len(prunedReadyIDs) > 0 {
			for _, id := range candIDs {
				cands := byID[id]
				if len(cands) == 0 {
					continue
				}
				img := finalByID[id]
				var chosen *prunedCandidate
				if img.Version != "" {
					for i := range cands {
						if cands[i].digest == img.Version {
							chosen = &cands[i]
							break
						}
					}
				} else if len(cands) == 1 {
					chosen = &cands[0]
				}
				if chosen == nil || chosen.digest == "" {
					continue
				}
				r := *chosen
				var blobData []byte
				if berr := tx.QueryRow(ctx, `SELECT data FROM turn_image_blobs WHERE digest=$1`, r.digest).Scan(&blobData); berr != nil {
					if errors.Is(berr, pgx.ErrNoRows) {
						continue
					}
					return berr
				}
				if _, verr := turnresult.ImageType(blobData); verr != nil {
					continue
				}
				allCWDs := make([]string, 0, len(r.boundCWDs)+1)
				for _, d := range r.boundCWDs {
					if d != "" && !slices.Contains(allCWDs, d) {
						allCWDs = append(allCWDs, d)
					}
				}
				if r.boundCWD != "" && !slices.Contains(allCWDs, r.boundCWD) {
					allCWDs = append(allCWDs, r.boundCWD)
				}
				effectiveBoundCWD := r.boundCWD
				if cleanSessCWD != "" && slices.Contains(allCWDs, cleanSessCWD) {
					effectiveBoundCWD = cleanSessCWD
				} else if effectiveBoundCWD == "" && len(allCWDs) > 0 {
					effectiveBoundCWD = allCWDs[0]
				}
				candRev := max(r.rev, summaryRev)
				stageRow := func(targetCWD string) (bool, error) {
					var stTurn, stDigest string
					var stGen, stRev int64
					var stAsset []byte
					if serr := tx.QueryRow(ctx, `SELECT turn_id, COALESCE(digest,''), source_generation, summary_revision, asset
						FROM turn_image_cwd_staging
						WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4 AND bound_cwd=$5`,
						ref.Machine, ref.Engine, ref.NativeID, r.id, targetCWD).Scan(&stTurn, &stDigest, &stGen, &stRev, &stAsset); serr == nil {
						willOverwrite := sourceGeneration > stGen ||
							(sourceGeneration == stGen && (candRev >= stRev || stTurn == "" || (stTurn != turn && candRev > 0)))
						if willOverwrite && stDigest != "" {
							if kerr := parkDisplacedTurnImage(ctx, tx, ref, turn, stTurn, r.id, stGen, stDigest, r.digest, stAsset, targetCWD, stRev, cleanSessCWD); kerr != nil {
								return false, kerr
							}
						}
					} else if !errors.Is(serr, pgx.ErrNoRows) {
						return false, serr
					}
					tag, uerr := tx.Exec(ctx, `INSERT INTO turn_image_cwd_staging(machine,engine,native_id,id,bound_cwd,turn_id,asset,digest,source_generation,summary_revision)
						VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
						ON CONFLICT (machine,engine,native_id,id,bound_cwd)
						DO UPDATE SET
							turn_id=CASE WHEN EXCLUDED.source_generation > turn_image_cwd_staging.source_generation THEN EXCLUDED.turn_id
							             WHEN EXCLUDED.turn_id='' THEN turn_image_cwd_staging.turn_id ELSE EXCLUDED.turn_id END,
							asset=EXCLUDED.asset,
							digest=EXCLUDED.digest,
							source_generation=EXCLUDED.source_generation,
							summary_revision=CASE
								WHEN EXCLUDED.source_generation > turn_image_cwd_staging.source_generation THEN EXCLUDED.summary_revision
								WHEN EXCLUDED.turn_id <> '' AND turn_image_cwd_staging.turn_id <> EXCLUDED.turn_id THEN EXCLUDED.summary_revision
								ELSE GREATEST(turn_image_cwd_staging.summary_revision, EXCLUDED.summary_revision)
							END
						WHERE EXCLUDED.source_generation > turn_image_cwd_staging.source_generation
						   OR (EXCLUDED.source_generation = turn_image_cwd_staging.source_generation
						       AND (
						           EXCLUDED.summary_revision >= turn_image_cwd_staging.summary_revision
						           OR (EXCLUDED.turn_id <> '' AND turn_image_cwd_staging.turn_id = '')
						           OR (EXCLUDED.turn_id <> '' AND turn_image_cwd_staging.turn_id <> EXCLUDED.turn_id AND EXCLUDED.summary_revision > 0)
						       ))`,
						ref.Machine, ref.Engine, ref.NativeID, r.id, targetCWD, turn, r.asset, r.digest, sourceGeneration, candRev)
					if uerr != nil {
						return false, uerr
					}
					return tag.RowsAffected() > 0, nil
				}
				shouldStage := false
				if effectiveBoundCWD != "" && cleanSessCWD != "" && effectiveBoundCWD != cleanSessCWD {
					if sourceGeneration > sessGen {
						shouldStage = true
					} else {
						var existingDigest, existingBoundCWD string
						prevErr := tx.QueryRow(ctx, `SELECT COALESCE(digest,''), bound_cwd FROM turn_images
							WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4`,
							ref.Machine, ref.Engine, ref.NativeID, r.id).Scan(&existingDigest, &existingBoundCWD)
						if prevErr != nil && !errors.Is(prevErr, pgx.ErrNoRows) {
							return prevErr
						}
						if prevErr == nil && existingBoundCWD != effectiveBoundCWD {
							if existingDigest == "" {
								shouldStage = existingBoundCWD != ""
							} else if existingDigest == r.digest {
								shouldStage = true
							} else {
								var existingData []byte
								if eberr := tx.QueryRow(ctx, `SELECT data FROM turn_image_blobs WHERE digest=$1`, existingDigest).Scan(&existingData); eberr != nil && !errors.Is(eberr, pgx.ErrNoRows) {
									return eberr
								}
								if _, verr := turnresult.ImageType(existingData); verr == nil {
									shouldStage = true
								}
							}
						}
					}
				}
				promoted := false
				if shouldStage {
					var uerr error
					promoted, uerr = stageRow(effectiveBoundCWD)
					if uerr != nil {
						return uerr
					}
				} else {
					var prevTurnID, prevDigest, prevBoundCWD string
					var prevGen, prevRev int64
					var prevAsset []byte
					if perr := tx.QueryRow(ctx, `SELECT turn_id, COALESCE(digest,''), bound_cwd, source_generation, summary_revision, asset
						FROM turn_images WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4`,
						ref.Machine, ref.Engine, ref.NativeID, r.id).Scan(&prevTurnID, &prevDigest, &prevBoundCWD, &prevGen, &prevRev, &prevAsset); perr == nil {
						willOverwrite := sourceGeneration > prevGen ||
							(sourceGeneration == prevGen && (candRev >= prevRev || prevTurnID == "" || (prevTurnID != turn && candRev > 0)))
						if willOverwrite && prevDigest != "" {
							if kerr := parkDisplacedTurnImage(ctx, tx, ref, turn, prevTurnID, r.id, prevGen, prevDigest, r.digest, prevAsset, prevBoundCWD, prevRev, cleanSessCWD); kerr != nil {
								return kerr
							}
						}
					} else if !errors.Is(perr, pgx.ErrNoRows) {
						return perr
					}
					tag, uerr := tx.Exec(ctx, `INSERT INTO turn_images(machine,engine,native_id,id,turn_id,asset,digest,source_generation,bound_cwd,summary_revision)
						VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT (machine,engine,native_id,id)
						DO UPDATE SET
							turn_id=CASE WHEN EXCLUDED.source_generation > turn_images.source_generation THEN EXCLUDED.turn_id
							             WHEN EXCLUDED.turn_id='' THEN turn_images.turn_id ELSE EXCLUDED.turn_id END,
							asset=EXCLUDED.asset,
							digest=EXCLUDED.digest,
							source_generation=EXCLUDED.source_generation,
							bound_cwd=CASE
								WHEN EXCLUDED.bound_cwd <> '' THEN EXCLUDED.bound_cwd
								WHEN turn_images.source_generation = EXCLUDED.source_generation AND turn_images.digest = EXCLUDED.digest AND turn_images.bound_cwd <> '' THEN turn_images.bound_cwd
								ELSE ''
							END,
							summary_revision=CASE
								WHEN EXCLUDED.source_generation > turn_images.source_generation THEN EXCLUDED.summary_revision
								WHEN EXCLUDED.turn_id <> '' AND turn_images.turn_id <> EXCLUDED.turn_id THEN EXCLUDED.summary_revision
								ELSE GREATEST(turn_images.summary_revision, EXCLUDED.summary_revision)
							END
						WHERE EXCLUDED.source_generation > turn_images.source_generation
						   OR (EXCLUDED.source_generation = turn_images.source_generation
						       AND (
						           EXCLUDED.summary_revision >= turn_images.summary_revision
						           OR (EXCLUDED.turn_id <> '' AND turn_images.turn_id = '')
						           OR (EXCLUDED.turn_id <> '' AND turn_images.turn_id <> EXCLUDED.turn_id AND EXCLUDED.summary_revision > 0)
						       ))`,
						ref.Machine, ref.Engine, ref.NativeID, r.id, turn, r.asset, r.digest, sourceGeneration, effectiveBoundCWD, candRev)
					if uerr != nil {
						return uerr
					}
					promoted = tag.RowsAffected() > 0
					if promoted && effectiveBoundCWD != "" {
						var stTurnID, stDigest string
						var stAsset []byte
						var stGen, stRev int64
						derr := tx.QueryRow(ctx, `DELETE FROM turn_image_cwd_staging
							WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4 AND bound_cwd=$5
							  AND (source_generation < $6
							       OR (source_generation = $6
							           AND ($7::bigint = 0 OR summary_revision <= $7
							                OR ($8 <> '' AND turn_id <> $8))))
							RETURNING turn_id, COALESCE(digest,''), asset, source_generation, summary_revision`,
							ref.Machine, ref.Engine, ref.NativeID, r.id, effectiveBoundCWD, sourceGeneration, candRev, turn).
							Scan(&stTurnID, &stDigest, &stAsset, &stGen, &stRev)
						if derr == nil && stDigest != "" {
							if perr := parkDisplacedTurnImage(ctx, tx, ref, turn, stTurnID, r.id, stGen, stDigest, r.digest, stAsset, effectiveBoundCWD, stRev, cleanSessCWD); perr != nil {
								return perr
							}
						} else if derr != nil && !errors.Is(derr, pgx.ErrNoRows) {
							return derr
						}
					}
				}
				for _, otherCWD := range allCWDs {
					if otherCWD != "" && otherCWD != effectiveBoundCWD {
						if _, uerr := stageRow(otherCWD); uerr != nil {
							return uerr
						}
					}
				}
				if promoted {
					if _, derr := tx.Exec(ctx, `DELETE FROM turn_image_pruned_candidates
						WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4
						  AND id=$5 AND source_generation=$6 AND digest=$7`,
						ref.Machine, ref.Engine, ref.NativeID, turn, r.id, sourceGeneration, r.digest); derr != nil {
						return derr
					}
					if s.hasLegacyPrunedPending && r.fromOld {
						if _, derr := tx.Exec(ctx, `UPDATE turn_image_pruned
							SET pending_asset=NULL, pending_digest=NULL, pending_bound_cwd=''
							WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4
							  AND id=$5 AND source_generation=$6 AND pending_digest=$7`,
							ref.Machine, ref.Engine, ref.NativeID, turn, r.id, sourceGeneration, r.digest); derr != nil {
							return derr
						}
					}
				}
			}
			// Under an active same-gen prune tombstone, clear stale bytes in
			// turn_images if the restored summary declares a newer Version before
			// PutTurnImage arrives, without deleting images already uploaded at a
			// strictly higher summary revision, while preserving any replaced
			// version still referenced by another turn's ready summary.
			for _, id := range prunedReadyIDs {
				img := finalByID[id]
				if img.Version == "" {
					continue
				}
				var delTurn, delDigest, delBoundCWD string
				var delAsset []byte
				var delGen, delRev int64
				derr := tx.QueryRow(ctx, `DELETE FROM turn_images
					WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4
					  AND id=$5 AND digest IS NOT NULL AND digest <> $7
					  AND (source_generation < $6 OR (source_generation = $6 AND ($8::bigint = 0 OR summary_revision <= $8)))
					RETURNING turn_id, COALESCE(digest,''), asset, bound_cwd, source_generation, summary_revision`,
					ref.Machine, ref.Engine, ref.NativeID, turn, id, sourceGeneration, img.Version, summaryRev).Scan(&delTurn, &delDigest, &delAsset, &delBoundCWD, &delGen, &delRev)
				if derr == nil && delDigest != "" {
					if perr := parkDisplacedTurnImage(ctx, tx, ref, turn, delTurn, id, delGen, delDigest, img.Version, delAsset, delBoundCWD, delRev, cleanSessCWD); perr != nil {
						return perr
					}
				} else if derr != nil && !errors.Is(derr, pgx.ErrNoRows) {
					return derr
				}
			}
		}
	}
	if hasExistingSummary && len(existingSummary.Images) > 0 {
		// When this turn supersedes a previously published version for an asset,
		// retire that superseded candidate from this turn (re-homing it to another
		// turn if another turn still references it) and record the retired digest
		// on turn_image_pruned so a late zero-rev replay after later removal
		// stays 404 instead of masquerading as an in-flight upload.
		for _, prev := range existingSummary.Images {
			if prev.ID == "" || prev.Status != "ready" || prev.Version == "" {
				continue
			}
			cur, ok := finalByID[prev.ID]
			if !ok || (cur.Status == "ready" && (cur.Version == "" || cur.Version == prev.Version)) {
				continue
			}
			if _, rerr := retireTurnCandidates(ctx, tx, ref, turn, prev.ID, sourceGeneration, summaryRev, []string{prev.Version}, false, cleanSessCWD); rerr != nil {
				return rerr
			}
			if _, derr := tx.Exec(ctx, `INSERT INTO turn_image_pruned(machine,engine,native_id,turn_id,id,source_generation,pruned_digests,summary_revision)
				VALUES($1, $2, $3, $4, $5, $6, $7, 0)
				ON CONFLICT (machine,engine,native_id,turn_id,id)
				DO UPDATE SET
					source_generation = GREATEST(turn_image_pruned.source_generation, EXCLUDED.source_generation),
					pruned_digests = CASE
						WHEN EXCLUDED.source_generation > turn_image_pruned.source_generation THEN EXCLUDED.pruned_digests
						ELSE ARRAY(SELECT DISTINCT x FROM unnest(turn_image_pruned.pruned_digests || EXCLUDED.pruned_digests) AS x WHERE x <> '')
					END,
					summary_revision = CASE
						WHEN EXCLUDED.source_generation > turn_image_pruned.source_generation THEN 0
						ELSE turn_image_pruned.summary_revision
					END
				WHERE EXCLUDED.source_generation >= turn_image_pruned.source_generation`,
				ref.Machine, ref.Engine, ref.NativeID, turn, prev.ID, sourceGeneration, []string{prev.Version}); derr != nil {
				return derr
			}
		}
	}
	if hasExistingSummary && len(existingSummary.Images) > 0 && len(finalImages) < turnresult.MaxAssets {
		var removedIDs []string
		seenRemoved := map[string]struct{}{}
		for _, prev := range existingSummary.Images {
			if prev.ID == "" {
				continue
			}
			if _, ok := finalByID[prev.ID]; ok {
				continue
			}
			if _, dup := seenRemoved[prev.ID]; dup {
				continue
			}
			seenRemoved[prev.ID] = struct{}{}
			removedIDs = append(removedIDs, prev.ID)
		}
		if len(removedIDs) > 0 {
			refRows, rerr := tx.Query(ctx, `SELECT DISTINCT p->>'attachment_id'
				FROM events e,
				     LATERAL jsonb_array_elements(
				       CASE WHEN jsonb_typeof(e.parts) = 'array' THEN e.parts ELSE '[]'::jsonb END
				     ) AS p
				WHERE e.machine=$1 AND e.engine=$2 AND e.native_id=$3
				  AND e.parts <> 'null'::jsonb
				  AND p->>'type' = 'image'
				  AND (p->>'attachment_id') = ANY($4::text[])`,
				ref.Machine, ref.Engine, ref.NativeID, removedIDs)
			if rerr != nil {
				return rerr
			}
			referenced := map[string]struct{}{}
			for refRows.Next() {
				var id string
				if serr := refRows.Scan(&id); serr != nil {
					refRows.Close()
					return serr
				}
				referenced[id] = struct{}{}
			}
			if rerr = refRows.Err(); rerr != nil {
				refRows.Close()
				return rerr
			}
			refRows.Close()
			for _, id := range removedIDs {
				if _, ok := referenced[id]; ok {
					continue
				}
				probe, merr := json.Marshal([]struct {
					ID     string `json:"id"`
					Status string `json:"status"`
				}{{ID: id, Status: "ready"}})
				if merr != nil {
					return merr
				}
				var survivorTurn string
				var survivorGen, survivorRev int64
				var survivorBody []byte
				qerr := tx.QueryRow(ctx, `SELECT r.turn_id, r.source_generation, r.summary_revision, r.body FROM turn_result_summaries r
					WHERE r.machine=$1 AND r.engine=$2 AND r.native_id=$3
					  AND r.turn_id <> $4
					  AND r.body->'images' @> $5::jsonb
					ORDER BY r.source_generation DESC, r.summary_revision DESC, r.turn_id DESC
					LIMIT 1`,
					ref.Machine, ref.Engine, ref.NativeID, turn, probe).Scan(&survivorTurn, &survivorGen, &survivorRev, &survivorBody)
				if qerr == nil && survivorTurn != "" {
					referenced[id] = struct{}{}
					survivorVersion := ""
					var survivorReply turnresult.Reply
					if json.Unmarshal(survivorBody, &survivorReply) == nil {
						for _, a := range survivorReply.Images {
							if a.ID == id && a.Status == "ready" && a.Version != "" {
								survivorVersion = a.Version
								break
							}
						}
					}
					// If this turn ALREADY uploaded a strictly higher-generation or
					// strictly higher-revision image ahead of this delayed prune
					// summary (e.g. A@30 before A@20 empty, or A@gen2 before A@gen1
					// empty), park it into A's candidates so A's matching ready summary
					// can always recover it even if B subsequently removes turn_images.
					var handoffDigests []string
					handoffExistingVersions := map[string]bool{}
					handoffHadUnversionedReady := false
					for _, prev := range existingSummary.Images {
						if prev.ID != id {
							continue
						}
						if prev.Version != "" {
							handoffExistingVersions[prev.Version] = true
							if !slices.Contains(handoffDigests, prev.Version) {
								handoffDigests = append(handoffDigests, prev.Version)
							}
						} else if prev.Status == "ready" {
							handoffHadUnversionedReady = true
						}
					}
					type handoffFuture struct {
						gen      int64
						digest   string
						asset    []byte
						boundCWD string
						rev      int64
					}
					var handoffFutures []handoffFuture
					var dg, bCWD, rowTurnID string
					var assetRaw []byte
					var rowGen, rowRev int64
					if ferr := tx.QueryRow(ctx, `SELECT turn_id, COALESCE(digest, ''), asset, bound_cwd, source_generation, summary_revision
						FROM turn_images
						WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4
						  AND (turn_id=$5 OR turn_id='')`,
						ref.Machine, ref.Engine, ref.NativeID, id, turn).Scan(&rowTurnID, &dg, &assetRaw, &bCWD, &rowGen, &rowRev); ferr == nil {
						if dg != "" {
							explicitlySuperseded := rowTurnID == turn && rowGen == sourceGeneration && summaryRev > 0 && rowRev > 0 && rowRev <= summaryRev
							isFuture := ((rowTurnID == turn || rowTurnID == "") && rowGen > sourceGeneration) ||
								(rowTurnID == turn && rowGen == sourceGeneration && summaryRev > 0 && rowRev > summaryRev) ||
								(rowTurnID == turn && !explicitlySuperseded && (rowGen > sumGen || (!handoffHadUnversionedReady && !handoffExistingVersions[dg])))
							if isFuture {
								handoffFutures = append(handoffFutures, handoffFuture{gen: rowGen, digest: dg, asset: assetRaw, boundCWD: bCWD, rev: rowRev})
							}
						}
					} else if !errors.Is(ferr, pgx.ErrNoRows) {
						return ferr
					}
					hfRows, hferr := tx.Query(ctx, `SELECT turn_id, COALESCE(digest, ''), asset, bound_cwd, source_generation, summary_revision
						FROM turn_image_cwd_staging
						WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4
						  AND (turn_id=$5 OR turn_id='')`,
						ref.Machine, ref.Engine, ref.NativeID, id, turn)
					if hferr != nil {
						return hferr
					}
					for hfRows.Next() {
						var sTurnID, sdg, sbCWD string
						var sAssetRaw []byte
						var sGen, sRev int64
						if serr := hfRows.Scan(&sTurnID, &sdg, &sAssetRaw, &sbCWD, &sGen, &sRev); serr != nil {
							hfRows.Close()
							return serr
						}
						if sdg != "" {
							explicitlySuperseded := sTurnID == turn && sGen == sourceGeneration && summaryRev > 0 && sRev > 0 && sRev <= summaryRev
							isFuture := ((sTurnID == turn || sTurnID == "") && sGen > sourceGeneration) ||
								(sTurnID == turn && sGen == sourceGeneration && summaryRev > 0 && sRev > summaryRev) ||
								(sTurnID == turn && !explicitlySuperseded && (sGen > sumGen || (!handoffHadUnversionedReady && !handoffExistingVersions[sdg])))
							if isFuture {
								handoffFutures = append(handoffFutures, handoffFuture{gen: sGen, digest: sdg, asset: sAssetRaw, boundCWD: sbCWD, rev: sRev})
							}
						}
					}
					if hferr = hfRows.Err(); hferr != nil {
						hfRows.Close()
						return hferr
					}
					hfRows.Close()
					transferMaxGen := max(sourceGeneration, survivorGen)
					if _, uerr := tx.Exec(ctx, `UPDATE turn_images
						SET turn_id=$5,
						    summary_revision=CASE WHEN source_generation=$7 THEN $8 ELSE 0 END
						WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4
						  AND (turn_id=$9 OR turn_id='')
						  AND ($12 = '' OR digest IS NULL OR digest = $12)
						  AND source_generation<=$6
						  AND NOT (turn_id=$9 AND source_generation=$10 AND $11::bigint > 0 AND summary_revision > $11)`,
						ref.Machine, ref.Engine, ref.NativeID, id, survivorTurn, transferMaxGen, survivorGen, survivorRev, turn, sourceGeneration, summaryRev, survivorVersion); uerr != nil {
						return uerr
					}
					if _, uerr := tx.Exec(ctx, `UPDATE turn_image_cwd_staging
						SET turn_id=$5,
						    summary_revision=CASE WHEN source_generation=$7 THEN $8 ELSE 0 END
						WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4
						  AND (turn_id=$9 OR turn_id='')
						  AND ($12 = '' OR digest IS NULL OR digest = $12)
						  AND source_generation<=$6
						  AND NOT (turn_id=$9 AND source_generation=$10 AND $11::bigint > 0 AND summary_revision > $11)`,
						ref.Machine, ref.Engine, ref.NativeID, id, survivorTurn, transferMaxGen, survivorGen, survivorRev, turn, sourceGeneration, summaryRev, survivorVersion); uerr != nil {
						return uerr
					}
					// Record a prune tombstone for the relinquishing turn so a late
					// same-generation replay for this turn cannot overwrite the survivor
					// or resurrect the image after the survivor later removes it too.
					retiredHandoff, rerr := retireTurnCandidates(ctx, tx, ref, turn, id, sourceGeneration, summaryRev, handoffDigests, handoffHadUnversionedReady, cleanSessCWD)
					if rerr != nil {
						return rerr
					}
					for _, dg := range retiredHandoff {
						if !slices.Contains(handoffDigests, dg) {
							handoffDigests = append(handoffDigests, dg)
						}
					}
					for _, hf := range handoffFutures {
						if hf.gen > sumGen {
							handoffDigests = slices.DeleteFunc(handoffDigests, func(d string) bool { return d == hf.digest })
						}
					}
					if handoffDigests == nil {
						handoffDigests = []string{}
					}
					if _, derr := tx.Exec(ctx, `INSERT INTO turn_image_pruned(machine,engine,native_id,turn_id,id,source_generation,pruned_digests,summary_revision)
						VALUES($1, $2, $3, $4, $5, $6, $7, $8)
						ON CONFLICT (machine,engine,native_id,turn_id,id)
						DO UPDATE SET
							source_generation = GREATEST(turn_image_pruned.source_generation, EXCLUDED.source_generation),
							pruned_digests = CASE
								WHEN EXCLUDED.source_generation > turn_image_pruned.source_generation THEN EXCLUDED.pruned_digests
								ELSE ARRAY(SELECT DISTINCT x FROM unnest(turn_image_pruned.pruned_digests || EXCLUDED.pruned_digests) AS x WHERE x <> '')
							END,
							summary_revision = CASE
								WHEN EXCLUDED.source_generation > turn_image_pruned.source_generation THEN EXCLUDED.summary_revision
								ELSE GREATEST(turn_image_pruned.summary_revision, EXCLUDED.summary_revision)
							END
						WHERE EXCLUDED.source_generation >= turn_image_pruned.source_generation`,
						ref.Machine, ref.Engine, ref.NativeID, turn, id, sourceGeneration, handoffDigests, summaryRev); derr != nil {
						return derr
					}
					for _, hf := range handoffFutures {
						if perr := parkTurnImageCandidate(ctx, tx, ref, turn, id, hf.gen, hf.digest, hf.asset, hf.boundCWD, hf.rev, cleanSessCWD); perr != nil {
							return perr
						}
					}
				} else if qerr != nil && !errors.Is(qerr, pgx.ErrNoRows) {
					return qerr
				}
			}
			pruneIDs := make([]string, 0, len(removedIDs))
			for _, id := range removedIDs {
				if _, ok := referenced[id]; !ok {
					pruneIDs = append(pruneIDs, id)
				}
			}
			if len(pruneIDs) > 0 {
				type futureCandidate struct {
					turnID   string
					id       string
					gen      int64
					digest   string
					asset    []byte
					boundCWD string
					rev      int64
				}
				var futureCands []futureCandidate
				prunedDigestsByID := map[string][]string{}
				existingVersionsByID := map[string]map[string]bool{}
				existingHadUnversionedReady := map[string]bool{}
				for _, prev := range existingSummary.Images {
					if prev.ID == "" || !slices.Contains(pruneIDs, prev.ID) {
						continue
					}
					if prev.Version != "" {
						if !slices.Contains(prunedDigestsByID[prev.ID], prev.Version) {
							prunedDigestsByID[prev.ID] = append(prunedDigestsByID[prev.ID], prev.Version)
						}
						if existingVersionsByID[prev.ID] == nil {
							existingVersionsByID[prev.ID] = map[string]bool{}
						}
						existingVersionsByID[prev.ID][prev.Version] = true
					} else if prev.Status == "ready" {
						existingHadUnversionedReady[prev.ID] = true
					}
				}
				for _, id := range pruneIDs {
					retired, rerr := retireTurnCandidates(ctx, tx, ref, turn, id, sourceGeneration, summaryRev, prunedDigestsByID[id], existingHadUnversionedReady[id], cleanSessCWD)
					if rerr != nil {
						return rerr
					}
					for _, dg := range retired {
						if !slices.Contains(prunedDigestsByID[id], dg) {
							prunedDigestsByID[id] = append(prunedDigestsByID[id], dg)
						}
					}
				}
				dRows, derr := tx.Query(ctx, `DELETE FROM turn_images
					WHERE machine=$1 AND engine=$2 AND native_id=$3
					  AND source_generation<=$5 AND id = ANY($6::text[])
					  AND (
					      turn_id=$4
					      OR turn_id=''
					      OR EXISTS (
					          SELECT 1 FROM turn_result_summaries prev_owner
					          WHERE prev_owner.machine = turn_images.machine
					            AND prev_owner.engine = turn_images.engine
					            AND prev_owner.native_id = turn_images.native_id
					            AND prev_owner.turn_id = turn_images.turn_id
					            AND NOT COALESCE(prev_owner.body->'images' @> jsonb_build_array(jsonb_build_object('id', turn_images.id, 'status', 'ready')), false)
					            AND (
					                turn_images.source_generation < prev_owner.source_generation
					                OR (turn_images.source_generation = prev_owner.source_generation AND turn_images.summary_revision <= prev_owner.summary_revision)
					            )
					      )
					  )
					RETURNING id, turn_id, COALESCE(digest, ''), asset, bound_cwd, source_generation, summary_revision`,
					ref.Machine, ref.Engine, ref.NativeID, turn, sourceGeneration, pruneIDs)
				if derr != nil {
					return derr
				}
				for dRows.Next() {
					var id, rowTurnID, dg, bCWD string
					var assetRaw []byte
					var rowGen, rowRev int64
					if serr := dRows.Scan(&id, &rowTurnID, &dg, &assetRaw, &bCWD, &rowGen, &rowRev); serr != nil {
						dRows.Close()
						return serr
					}
					if dg != "" {
						explicitlySuperseded := rowTurnID == turn && rowGen == sourceGeneration && summaryRev > 0 && rowRev > 0 && rowRev <= summaryRev
						isNewVersionInFlight := (rowTurnID == turn || rowTurnID == "") && !explicitlySuperseded && (rowGen > sumGen ||
							(!existingHadUnversionedReady[id] && !existingVersionsByID[id][dg]) ||
							(rowGen == sourceGeneration && summaryRev > 0 && rowRev > summaryRev))
						if rowTurnID != "" && rowTurnID != turn {
							// Park rows belonging to another turn whose summary omitted id
							// (for example an unversioned in-flight upload before that turn's
							// updated summary arrives) so that turn's ready summary can
							// still promote it while keeping turn_images empty until then.
							futureCands = append(futureCands, futureCandidate{turnID: rowTurnID, id: id, gen: rowGen, digest: dg, asset: assetRaw, boundCWD: bCWD, rev: rowRev})
						} else if isNewVersionInFlight {
							futureCands = append(futureCands, futureCandidate{turnID: rowTurnID, id: id, gen: rowGen, digest: dg, asset: assetRaw, boundCWD: bCWD, rev: rowRev})
						} else if !slices.Contains(prunedDigestsByID[id], dg) {
							prunedDigestsByID[id] = append(prunedDigestsByID[id], dg)
						}
					}
				}
				if derr = dRows.Err(); derr != nil {
					dRows.Close()
					return derr
				}
				dRows.Close()
				sRows, derr := tx.Query(ctx, `DELETE FROM turn_image_cwd_staging
					WHERE machine=$1 AND engine=$2 AND native_id=$3
					  AND source_generation<=$5 AND id = ANY($6::text[])
					  AND (
					      turn_id=$4
					      OR turn_id=''
					      OR EXISTS (
					          SELECT 1 FROM turn_result_summaries prev_owner
					          WHERE prev_owner.machine = turn_image_cwd_staging.machine
					            AND prev_owner.engine = turn_image_cwd_staging.engine
					            AND prev_owner.native_id = turn_image_cwd_staging.native_id
					            AND prev_owner.turn_id = turn_image_cwd_staging.turn_id
					            AND NOT COALESCE(prev_owner.body->'images' @> jsonb_build_array(jsonb_build_object('id', turn_image_cwd_staging.id, 'status', 'ready')), false)
					            AND (
					                turn_image_cwd_staging.source_generation < prev_owner.source_generation
					                OR (turn_image_cwd_staging.source_generation = prev_owner.source_generation AND turn_image_cwd_staging.summary_revision <= prev_owner.summary_revision)
					            )
					      )
					  )
					RETURNING id, turn_id, COALESCE(digest, ''), asset, bound_cwd, source_generation, summary_revision`,
					ref.Machine, ref.Engine, ref.NativeID, turn, sourceGeneration, pruneIDs)
				if derr != nil {
					return derr
				}
				for sRows.Next() {
					var id, rowTurnID, dg, bCWD string
					var assetRaw []byte
					var rowGen, rowRev int64
					if serr := sRows.Scan(&id, &rowTurnID, &dg, &assetRaw, &bCWD, &rowGen, &rowRev); serr != nil {
						sRows.Close()
						return serr
					}
					if dg != "" {
						explicitlySuperseded := rowTurnID == turn && rowGen == sourceGeneration && summaryRev > 0 && rowRev > 0 && rowRev <= summaryRev
						isNewVersionInFlight := (rowTurnID == turn || rowTurnID == "") && !explicitlySuperseded && (rowGen > sumGen ||
							(!existingHadUnversionedReady[id] && !existingVersionsByID[id][dg]) ||
							(rowGen == sourceGeneration && summaryRev > 0 && rowRev > summaryRev))
						if rowTurnID != "" && rowTurnID != turn {
							futureCands = append(futureCands, futureCandidate{turnID: rowTurnID, id: id, gen: rowGen, digest: dg, asset: assetRaw, boundCWD: bCWD, rev: rowRev})
						} else if isNewVersionInFlight {
							futureCands = append(futureCands, futureCandidate{turnID: rowTurnID, id: id, gen: rowGen, digest: dg, asset: assetRaw, boundCWD: bCWD, rev: rowRev})
						} else if !slices.Contains(prunedDigestsByID[id], dg) {
							prunedDigestsByID[id] = append(prunedDigestsByID[id], dg)
						}
					}
				}
				if derr = sRows.Err(); derr != nil {
					sRows.Close()
					return derr
				}
				sRows.Close()
				for _, fc := range futureCands {
					if (fc.turnID == "" || fc.turnID == turn) && fc.gen > sumGen {
						prunedDigestsByID[fc.id] = slices.DeleteFunc(prunedDigestsByID[fc.id], func(d string) bool { return d == fc.digest })
					}
				}
				for _, id := range pruneIDs {
					digests := prunedDigestsByID[id]
					if digests == nil {
						digests = []string{}
					}
					if _, derr := tx.Exec(ctx, `INSERT INTO turn_image_pruned(machine,engine,native_id,turn_id,id,source_generation,pruned_digests,summary_revision)
						VALUES($1, $2, $3, $4, $5, $6, $7, $8)
						ON CONFLICT (machine,engine,native_id,turn_id,id)
						DO UPDATE SET
							source_generation = GREATEST(turn_image_pruned.source_generation, EXCLUDED.source_generation),
							pruned_digests = CASE
								WHEN EXCLUDED.source_generation > turn_image_pruned.source_generation THEN EXCLUDED.pruned_digests
								ELSE ARRAY(SELECT DISTINCT x FROM unnest(turn_image_pruned.pruned_digests || EXCLUDED.pruned_digests) AS x WHERE x <> '')
							END,
							summary_revision = CASE
								WHEN EXCLUDED.source_generation > turn_image_pruned.source_generation THEN EXCLUDED.summary_revision
								ELSE GREATEST(turn_image_pruned.summary_revision, EXCLUDED.summary_revision)
							END
						WHERE EXCLUDED.source_generation >= turn_image_pruned.source_generation`,
						ref.Machine, ref.Engine, ref.NativeID, turn, id, sourceGeneration, digests, summaryRev); derr != nil {
						return derr
					}
				}
				// Park any higher-revision images (or displaced other-turn /
				// unattributed in-flight uploads) into turn_image_pruned_candidates
				// so the matching ready summary promotes them back cleanly.
				for _, fc := range futureCands {
					if fc.turnID == "" || fc.turnID == turn {
						if perr := storeTurnImageCandidate(ctx, tx, ref, fc.turnID, fc.id, fc.gen, fc.digest, fc.asset, fc.boundCWD, fc.rev, cleanSessCWD); perr != nil {
							return perr
						}
					} else {
						if perr := parkTurnImageCandidate(ctx, tx, ref, fc.turnID, fc.id, fc.gen, fc.digest, fc.asset, fc.boundCWD, fc.rev, cleanSessCWD); perr != nil {
							return perr
						}
					}
				}
			}
		}
	}
	return tx.Commit(ctx)
}

func parkDisplacedTurnImage(ctx context.Context, tx pgx.Tx, ref store.Ref, newTurnID, oldTurnID, id string, oldGen int64, oldDigest, newDigest string, oldAsset []byte, oldBoundCWD string, oldRev int64, cleanSessCWD string) error {
	if oldDigest == "" {
		return nil
	}
	if oldTurnID != "" && ((newTurnID != "" && oldTurnID != newTurnID) || (newTurnID == "" && oldDigest != newDigest)) {
		return parkTurnImageCandidate(ctx, tx, ref, oldTurnID, id, oldGen, oldDigest, oldAsset, oldBoundCWD, oldRev, cleanSessCWD)
	}
	if oldDigest == newDigest {
		return nil
	}
	probe, merr := json.Marshal([]struct {
		ID      string `json:"id"`
		Status  string `json:"status"`
		Version string `json:"version"`
	}{{ID: id, Status: "ready", Version: oldDigest}})
	if merr != nil {
		return merr
	}
	var targetTurn string
	var targetGen, targetRev int64
	qerr := tx.QueryRow(ctx, `SELECT r.turn_id, r.source_generation, r.summary_revision FROM turn_result_summaries r
		WHERE r.machine=$1 AND r.engine=$2 AND r.native_id=$3
		  AND r.body->'images' @> $4::jsonb
		ORDER BY (r.turn_id <> $5) DESC, (r.source_generation = $6) DESC, r.source_generation DESC, r.summary_revision DESC, r.turn_id DESC
		LIMIT 1`,
		ref.Machine, ref.Engine, ref.NativeID, probe, newTurnID, oldGen).Scan(&targetTurn, &targetGen, &targetRev)
	if errors.Is(qerr, pgx.ErrNoRows) {
		if oldTurnID == "" {
			return storeTurnImageCandidate(ctx, tx, ref, "", id, oldGen, oldDigest, oldAsset, oldBoundCWD, oldRev, cleanSessCWD)
		}
		return nil
	}
	if qerr != nil {
		return qerr
	}
	// Never stamp another turn's higher summary_revision or a previous
	// generation's summary_revision onto targetTurn's candidate (which would
	// inflate targetTurn's monotonic revision on promotion).
	var parkRev int64
	if targetGen == oldGen {
		parkRev = targetRev
	}
	if targetTurn == oldTurnID && oldRev > parkRev {
		parkRev = oldRev
	}
	return parkTurnImageCandidate(ctx, tx, ref, targetTurn, id, oldGen, oldDigest, oldAsset, oldBoundCWD, parkRev, cleanSessCWD)
}

func retireTurnCandidates(ctx context.Context, tx pgx.Tx, ref store.Ref, turnID, id string, gen, summaryRev int64, onlyDigests []string, retireAllZeroRev bool, cleanSessCWD string) ([]string, error) {
	if turnID == "" || id == "" {
		return nil, nil
	}
	if onlyDigests == nil {
		onlyDigests = []string{}
	}
	rows, err := tx.Query(ctx, `DELETE FROM turn_image_pruned_candidates
		WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4 AND id=$5 AND source_generation=$6
		  AND (
		      ($9::bool AND summary_revision = 0)
		      OR (summary_revision = 0 AND digest = ANY($7::text[]))
		      OR ($8::bigint > 0 AND summary_revision > 0 AND summary_revision <= $8)
		  )
		RETURNING digest, asset, bound_cwd, bound_cwds`,
		ref.Machine, ref.Engine, ref.NativeID, turnID, id, gen, onlyDigests, summaryRev, retireAllZeroRev)
	if err != nil {
		return nil, err
	}
	type retiredRow struct {
		digest    string
		asset     []byte
		boundCWD  string
		boundCWDs []string
	}
	var retired []retiredRow
	for rows.Next() {
		var rr retiredRow
		if serr := rows.Scan(&rr.digest, &rr.asset, &rr.boundCWD, &rr.boundCWDs); serr != nil {
			rows.Close()
			return nil, serr
		}
		retired = append(retired, rr)
	}
	if rerr := rows.Err(); rerr != nil {
		rows.Close()
		return nil, rerr
	}
	rows.Close()
	digests := make([]string, 0, len(retired))
	for _, rr := range retired {
		digests = append(digests, rr.digest)
		probe, merr := json.Marshal([]struct {
			ID      string `json:"id"`
			Status  string `json:"status"`
			Version string `json:"version"`
		}{{ID: id, Status: "ready", Version: rr.digest}})
		if merr != nil {
			return nil, merr
		}
		var otherTurn string
		var otherGen, otherRev int64
		qerr := tx.QueryRow(ctx, `SELECT r.turn_id, r.source_generation, r.summary_revision FROM turn_result_summaries r
			WHERE r.machine=$1 AND r.engine=$2 AND r.native_id=$3 AND r.turn_id <> $4
			  AND r.body->'images' @> $5::jsonb
			ORDER BY (r.source_generation = $6) DESC, r.source_generation DESC, r.summary_revision DESC, r.turn_id DESC
			LIMIT 1`,
			ref.Machine, ref.Engine, ref.NativeID, turnID, probe, gen).Scan(&otherTurn, &otherGen, &otherRev)
		if qerr == nil && otherTurn != "" {
			var parkRev int64
			if otherGen == gen {
				parkRev = otherRev
			}
			if perr := parkTurnImageCandidate(ctx, tx, ref, otherTurn, id, gen, rr.digest, rr.asset, rr.boundCWD, parkRev, cleanSessCWD); perr != nil {
				return nil, perr
			}
			for _, extraCWD := range rr.boundCWDs {
				if extraCWD != "" && extraCWD != rr.boundCWD {
					if perr := parkTurnImageCandidate(ctx, tx, ref, otherTurn, id, gen, rr.digest, rr.asset, extraCWD, parkRev, cleanSessCWD); perr != nil {
						return nil, perr
					}
				}
			}
		} else if qerr != nil && !errors.Is(qerr, pgx.ErrNoRows) {
			return nil, qerr
		}
	}
	return digests, nil
}

func parkTurnImageCandidate(ctx context.Context, tx pgx.Tx, ref store.Ref, turnID, id string, gen int64, digest string, asset []byte, boundCWD string, rev int64, cleanSessCWD string) error {
	if turnID == "" || id == "" || digest == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO turn_image_pruned(machine,engine,native_id,turn_id,id,source_generation,pruned_digests,summary_revision)
		VALUES($1, $2, $3, $4, $5, $6, '{}'::text[], 0)
		ON CONFLICT (machine,engine,native_id,turn_id,id)
		DO UPDATE SET
			source_generation = GREATEST(turn_image_pruned.source_generation, EXCLUDED.source_generation),
			pruned_digests = CASE
				WHEN EXCLUDED.source_generation > turn_image_pruned.source_generation THEN '{}'::text[]
				ELSE turn_image_pruned.pruned_digests
			END,
			summary_revision = CASE
				WHEN EXCLUDED.source_generation > turn_image_pruned.source_generation THEN 0
				ELSE turn_image_pruned.summary_revision
			END
		WHERE EXCLUDED.source_generation >= turn_image_pruned.source_generation`,
		ref.Machine, ref.Engine, ref.NativeID, turnID, id, gen); err != nil {
		return err
	}
	return storeTurnImageCandidate(ctx, tx, ref, turnID, id, gen, digest, asset, boundCWD, rev, cleanSessCWD)
}

func storeTurnImageCandidate(ctx context.Context, tx pgx.Tx, ref store.Ref, turnID, id string, gen int64, digest string, asset []byte, boundCWD string, rev int64, cleanSessCWD string) error {
	if id == "" || digest == "" {
		return nil
	}
	boundCWDs := []string{}
	if boundCWD != "" {
		boundCWDs = []string{boundCWD}
	}
	_, err := tx.Exec(ctx, `INSERT INTO turn_image_pruned_candidates(machine,engine,native_id,turn_id,id,source_generation,digest,asset,bound_cwd,bound_cwds,summary_revision)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		ON CONFLICT (machine,engine,native_id,turn_id,id,source_generation,digest)
		DO UPDATE SET
			asset = EXCLUDED.asset,
			summary_revision = GREATEST(turn_image_pruned_candidates.summary_revision, EXCLUDED.summary_revision),
			bound_cwd = CASE
				WHEN EXCLUDED.bound_cwd = $12 AND $12 <> '' THEN EXCLUDED.bound_cwd
				WHEN turn_image_pruned_candidates.bound_cwd = $12 AND $12 <> '' THEN turn_image_pruned_candidates.bound_cwd
				WHEN turn_image_pruned_candidates.bound_cwd = '' AND EXCLUDED.bound_cwd <> '' THEN EXCLUDED.bound_cwd
				ELSE turn_image_pruned_candidates.bound_cwd
			END,
			bound_cwds = ARRAY(
				SELECT DISTINCT x
				FROM unnest(
					turn_image_pruned_candidates.bound_cwds
					|| CASE WHEN turn_image_pruned_candidates.bound_cwd <> '' THEN ARRAY[turn_image_pruned_candidates.bound_cwd] ELSE '{}'::text[] END
					|| EXCLUDED.bound_cwds
				) AS x
				WHERE x <> ''
			)`,
		ref.Machine, ref.Engine, ref.NativeID, turnID, id, gen, digest, asset, boundCWD, boundCWDs, rev, cleanSessCWD)
	return err
}

func (s *Store) IsTurnImageRemoved(ctx context.Context, ref store.Ref, turnID, id string) (bool, error) {
	if turnID == "" || id == "" {
		return false, nil
	}
	var sumBody []byte
	var sumGen, sumRev int64
	err := s.pool.QueryRow(ctx, `SELECT r.body, r.source_generation, r.summary_revision FROM turn_result_summaries r
		WHERE r.machine=$1 AND r.engine=$2 AND r.native_id=$3 AND r.turn_id=$4
		  AND NOT EXISTS (
		      SELECT 1 FROM sessions s
		      WHERE s.machine=r.machine AND s.engine=r.engine AND s.native_id=r.native_id AND s.owner<>''
		  )`,
		ref.Machine, ref.Engine, ref.NativeID, turnID).Scan(&sumBody, &sumGen, &sumRev)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var summary turnresult.Reply
	if err := json.Unmarshal(sumBody, &summary); err != nil {
		return false, err
	}
	if summary.Review.Summary.Status == "pending" || len(summary.Images) >= turnresult.MaxAssets {
		return false, nil
	}
	for _, img := range summary.Images {
		if img.ID == id {
			return false, nil
		}
	}
	// Require a prune tombstone for (turnID, id) so an older summary that
	// simply has not observed a newly uploaded image yet never triggers a
	// terminal 404 while the source daemon is offline. Older-generation
	// tombstones stay preserved when subsequent summaries continue omitting id
	// (without bumping pruned.source_generation, so higher-gen uploads still
	// succeed normally).
	var prunedGen int64
	var prunedDigests []string
	err = s.pool.QueryRow(ctx, `SELECT source_generation, COALESCE(pruned_digests, '{}'::text[]) FROM turn_image_pruned
		WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4 AND id=$5`,
		ref.Machine, ref.Engine, ref.NativeID, turnID, id).Scan(&prunedGen, &prunedDigests)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if prunedGen < sumGen {
		prunedDigests = []string{}
	}
	var hasNewer bool
	if err := s.pool.QueryRow(ctx, `SELECT
		EXISTS (
			SELECT 1 FROM turn_images i
			WHERE i.machine=$1 AND i.engine=$2 AND i.native_id=$3 AND i.id=$4
			  AND (i.turn_id=$5 OR i.turn_id='')
			  AND i.digest IS NOT NULL
			  AND (
			      i.source_generation > $6
			      OR (i.source_generation = $6 AND (
			          i.summary_revision > $7
			          OR (i.summary_revision = 0 AND NOT (i.digest = ANY($8::text[])))
			      ))
			  )
		)
		OR EXISTS (
			SELECT 1 FROM turn_image_cwd_staging st
			WHERE st.machine=$1 AND st.engine=$2 AND st.native_id=$3 AND st.id=$4
			  AND (st.turn_id=$5 OR st.turn_id='')
			  AND st.digest IS NOT NULL
			  AND (
			      st.source_generation > $6
			      OR (st.source_generation = $6 AND (
			          st.summary_revision > $7
			          OR (st.summary_revision = 0 AND NOT (st.digest = ANY($8::text[])))
			      ))
			  )
		)
		OR EXISTS (
			SELECT 1 FROM turn_image_pruned_candidates c
			WHERE c.machine=$1 AND c.engine=$2 AND c.native_id=$3
			  AND (c.turn_id=$5 OR c.turn_id='') AND c.id=$4
			  AND (
			      c.source_generation > $6
			      OR (c.source_generation = $6 AND (
			          c.summary_revision > $7
			          OR (c.summary_revision = 0 AND NOT (c.digest = ANY($8::text[])))
			      ))
			  )
		)
		OR EXISTS (
			SELECT 1 FROM events e,
			     LATERAL jsonb_array_elements(
			       CASE WHEN jsonb_typeof(e.parts) = 'array' THEN e.parts ELSE '[]'::jsonb END
			     ) AS p
			WHERE e.machine=$1 AND e.engine=$2 AND e.native_id=$3
			  AND e.turn_id=$5
			  AND e.parts <> 'null'::jsonb
			  AND p->>'type' = 'image'
			  AND p->>'attachment_id' = $4
		)`,
		ref.Machine, ref.Engine, ref.NativeID, id, turnID, sumGen, sumRev, prunedDigests).Scan(&hasNewer); err != nil {
		return false, err
	}
	return !hasNewer, nil
}

func (s *Store) GetTurnImageForTurn(ctx context.Context, ref store.Ref, turn, id string) (store.TurnImage, error) {
	if id == "" {
		return store.TurnImage{}, turnresult.ErrNotFound
	}
	var sumBody []byte
	var sumGen, sumRev int64
	var err error
	if turn != "" {
		err = s.pool.QueryRow(ctx, `SELECT r.body, r.source_generation, r.summary_revision FROM turn_result_summaries r
			WHERE r.machine=$1 AND r.engine=$2 AND r.native_id=$3 AND r.turn_id=$4
			  AND NOT EXISTS (
			      SELECT 1 FROM sessions s
			      WHERE s.machine=r.machine AND s.engine=r.engine AND s.native_id=r.native_id AND s.owner<>''
			  )`,
			ref.Machine, ref.Engine, ref.NativeID, turn).Scan(&sumBody, &sumGen, &sumRev)
	} else {
		err = s.latestImageSummary(ctx, ref, id).Scan(&turn, &sumBody, &sumGen, &sumRev)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return store.TurnImage{}, turnresult.ErrNotFound
	}
	if err != nil {
		return store.TurnImage{}, err
	}
	var summary turnresult.Reply
	if err := json.Unmarshal(sumBody, &summary); err != nil {
		return store.TurnImage{}, err
	}
	var expected turnresult.Asset
	found := false
	for _, a := range summary.Images {
		if a.ID == id && a.Status == "ready" {
			expected = a
			found = true
			break
		}
	}
	if !found {
		return store.TurnImage{}, turnresult.ErrNotFound
	}
	var assetRaw, data []byte
	var rev int64
	if expected.Version != "" {
		err = s.pool.QueryRow(ctx, `SELECT st.asset, b.data, st.summary_revision
			FROM turn_image_cwd_staging st
			JOIN turn_image_blobs b ON b.digest = st.digest
			WHERE st.machine=$1 AND st.engine=$2 AND st.native_id=$3 AND st.id=$4
			  AND st.digest=$5
			ORDER BY (st.turn_id=$6) DESC, (st.source_generation=$7) DESC, st.source_generation DESC, st.summary_revision DESC, st.bound_cwd ASC
			LIMIT 1`,
			ref.Machine, ref.Engine, ref.NativeID, id, expected.Version, turn, sumGen).Scan(&assetRaw, &data, &rev)
		if errors.Is(err, pgx.ErrNoRows) {
			err = s.pool.QueryRow(ctx, `SELECT c.asset, b.data, c.summary_revision
				FROM turn_image_pruned_candidates c
				JOIN turn_image_blobs b ON b.digest = c.digest
				WHERE c.machine=$1 AND c.engine=$2 AND c.native_id=$3
				  AND c.id=$4 AND c.digest=$5
				ORDER BY (c.turn_id=$6) DESC, (c.source_generation=$7) DESC, c.source_generation DESC, c.summary_revision DESC, c.turn_id DESC
				LIMIT 1`,
				ref.Machine, ref.Engine, ref.NativeID, id, expected.Version, turn, sumGen).Scan(&assetRaw, &data, &rev)
		}
	} else {
		err = s.pool.QueryRow(ctx, `SELECT asset, data, summary_revision FROM (
				SELECT i.asset, b.data, i.source_generation, i.summary_revision, 0 AS src_rank, '' AS tie
				FROM turn_images i
				JOIN turn_image_blobs b ON b.digest = i.digest
				WHERE i.machine=$1 AND i.engine=$2 AND i.native_id=$3 AND i.id=$4
				  AND i.turn_id=$5 AND i.source_generation <= $6
				  AND ($7::bigint = 0 OR i.source_generation < $6 OR i.summary_revision <= $7)
				  AND i.asset->>'status' = 'ready' AND i.digest IS NOT NULL AND i.digest <> ''
				UNION ALL
				SELECT st.asset, b.data, st.source_generation, st.summary_revision, 1 AS src_rank, st.bound_cwd AS tie
				FROM turn_image_cwd_staging st
				JOIN turn_image_blobs b ON b.digest = st.digest
				WHERE st.machine=$1 AND st.engine=$2 AND st.native_id=$3 AND st.id=$4
				  AND st.turn_id=$5 AND st.source_generation <= $6
				  AND ($7::bigint = 0 OR st.source_generation < $6 OR st.summary_revision <= $7)
				  AND st.digest IS NOT NULL AND st.digest <> ''
				UNION ALL
				SELECT c.asset, b.data, c.source_generation, c.summary_revision, 2 AS src_rank, c.digest AS tie
				FROM turn_image_pruned_candidates c
				JOIN turn_image_blobs b ON b.digest = c.digest
				WHERE c.machine=$1 AND c.engine=$2 AND c.native_id=$3 AND c.id=$4
				  AND c.turn_id=$5 AND c.source_generation <= $6
				  AND ($7::bigint = 0 OR c.source_generation < $6 OR c.summary_revision <= $7)
			) u
			ORDER BY u.source_generation DESC, u.summary_revision DESC, u.src_rank ASC, u.tie ASC
			LIMIT 1`,
			ref.Machine, ref.Engine, ref.NativeID, id, turn, sumGen, sumRev).Scan(&assetRaw, &data, &rev)
		if errors.Is(err, pgx.ErrNoRows) {
			probeReady, merr := json.Marshal([]struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			}{{ID: id, Status: "ready"}})
			if merr != nil {
				return store.TurnImage{}, merr
			}
			err = s.pool.QueryRow(ctx, `SELECT i.asset, b.data, i.summary_revision
				FROM turn_images i
				JOIN turn_image_blobs b ON b.digest = i.digest
				WHERE i.machine=$1 AND i.engine=$2 AND i.native_id=$3 AND i.id=$4
				  AND i.asset->>'status' = 'ready' AND i.digest IS NOT NULL AND i.digest <> ''
				  AND (i.source_generation <= $6
				       OR i.source_generation <= COALESCE((SELECT s.source_generation FROM sessions s
				           WHERE s.machine=$1 AND s.engine=$2 AND s.native_id=$3), -1))
				  AND (i.turn_id = $5 OR i.turn_id = ''
				       OR EXISTS (
				           SELECT 1 FROM turn_result_summaries r
				           WHERE r.machine=i.machine AND r.engine=i.engine AND r.native_id=i.native_id
				             AND r.turn_id=i.turn_id
				             AND r.body->'images' @> $7::jsonb
				             AND EXISTS (
				                 SELECT 1 FROM jsonb_array_elements(r.body->'images') elem
				                 WHERE elem->>'id' = i.id AND elem->>'status' = 'ready'
				                   AND (COALESCE(elem->>'version', '') = '' OR elem->>'version' = i.digest)
				             )
				       ))`,
				ref.Machine, ref.Engine, ref.NativeID, id, turn, sumGen, probeReady).Scan(&assetRaw, &data, &rev)
		}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return store.TurnImage{}, turnresult.ErrNotFound
	}
	if err != nil {
		return store.TurnImage{}, err
	}
	if len(data) == 0 || (expected.Version != "" && turnresult.Digest(data) != expected.Version) {
		return store.TurnImage{}, turnresult.ErrNotFound
	}
	mime, verr := turnresult.ImageType(data)
	if verr != nil {
		return store.TurnImage{}, turnresult.ErrNotFound
	}
	var asset turnresult.Asset
	if err := json.Unmarshal(assetRaw, &asset); err != nil {
		return store.TurnImage{}, err
	}
	asset.ID = id
	asset.Status = "ready"
	if expected.Version != "" {
		asset.Version = expected.Version
	} else {
		asset.Version = turnresult.Digest(data)
	}
	asset.Size = int64(len(data))
	if asset.MIME == "" {
		asset.MIME = mime
	}
	if asset.Name == "" {
		asset.Name = expected.Name
	}
	return store.TurnImage{
		Ref:              ref,
		TurnID:           turn,
		Asset:            asset,
		Data:             data,
		SourceGeneration: sumGen,
		SummaryRevision:  rev,
	}, nil
}

func (s *Store) GetTurnSummary(ctx context.Context, ref store.Ref, turn string) (turnresult.Reply, error) {
	var result turnresult.Reply
	var body []byte
	err := s.pool.QueryRow(ctx, `SELECT r.body FROM turn_result_summaries r
		WHERE r.machine=$1 AND r.engine=$2 AND r.native_id=$3 AND r.turn_id=$4
		AND NOT EXISTS (
			SELECT 1 FROM sessions s
			WHERE s.machine=r.machine AND s.engine=r.engine AND s.native_id=r.native_id AND s.owner<>''
		)`,
		ref.Machine, ref.Engine, ref.NativeID, turn).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, turnresult.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(body, &result)
	}
	return result, err
}

func (s *Store) latestImageSummary(ctx context.Context, ref store.Ref, id string) pgx.Row {
	return s.pool.QueryRow(ctx, `SELECT r.turn_id, r.body, r.source_generation, r.summary_revision FROM turn_result_summaries r
		WHERE r.machine=$1 AND r.engine=$2 AND r.native_id=$3
		  AND r.body->'images' @> jsonb_build_array(jsonb_build_object('id', $4::text))
		  AND NOT EXISTS (
		      SELECT 1 FROM sessions s
		      WHERE s.machine=r.machine AND s.engine=r.engine AND s.native_id=r.native_id AND s.owner<>''
		  )
		ORDER BY r.source_generation DESC, r.summary_revision DESC, r.turn_id DESC
		LIMIT 1`, ref.Machine, ref.Engine, ref.NativeID, id)
}

func (s *Store) LookupTurnSummaryAsset(ctx context.Context, ref store.Ref, assetID string) (turnresult.Asset, bool, error) {
	if assetID == "" {
		return turnresult.Asset{}, false, nil
	}
	var body []byte
	err := s.latestImageSummary(ctx, ref, assetID).Scan(nil, &body, nil, nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return turnresult.Asset{}, false, nil
	}
	if err != nil {
		return turnresult.Asset{}, false, err
	}
	var sum turnresult.Reply
	if err = json.Unmarshal(body, &sum); err != nil {
		return turnresult.Asset{}, false, err
	}
	for _, a := range sum.Images {
		if a.ID == assetID {
			return a, true, nil
		}
	}
	return turnresult.Asset{}, false, nil
}

func (s *Store) PutImageUpload(ctx context.Context, machine, owner, id string, c turnresult.Content) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.Exec(ctx, `DELETE FROM turn_image_uploads WHERE expires_at <= now()`); err != nil {
		return err
	}
	// Serialize the storage budget per account across gateway processes.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,7501001))`, owner); err != nil {
		return err
	}
	var count int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM turn_image_uploads WHERE owner=$1 AND (machine,id) <> ($2,$3)`, owner, machine, id).Scan(&count); err != nil {
		return err
	}
	if count >= 128 {
		return turnresult.ErrUpload
	}
	_, err = tx.Exec(ctx, `INSERT INTO turn_image_uploads(machine,owner,id,mime,data,expires_at)
		VALUES($1,$2,$3,$4,$5,now()+interval '24 hours') ON CONFLICT(machine,owner,id)
		DO UPDATE SET expires_at=EXCLUDED.expires_at`, machine, owner, id, c.MIME, c.Data)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) GetImageUpload(ctx context.Context, machine, owner, id string) (turnresult.Content, error) {
	var c turnresult.Content
	err := s.pool.QueryRow(ctx, `SELECT mime,data FROM turn_image_uploads
		WHERE machine=$1 AND owner=$2 AND id=$3 AND expires_at>now()`, machine, owner, id).Scan(&c.MIME, &c.Data)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, turnresult.ErrNotFound
	}
	return c, err
}

func (s *Store) enqueueOnce(ctx context.Context, machine, key string, payload []byte) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `INSERT INTO commands(machine,payload,request_key)
		VALUES($1,$2::jsonb,$3) ON CONFLICT (machine,request_key) WHERE request_key IS NOT NULL
        DO UPDATE SET request_key=EXCLUDED.request_key WHERE
            commands.payload=EXCLUDED.payload OR
            (NOT (commands.payload ? 'request_digest') AND commands.payload=EXCLUDED.payload - 'request_digest') OR
            (EXCLUDED.payload->>'request_digest' <> '' AND
                commands.payload->>'request_digest' = EXCLUDED.payload->>'request_digest' AND
                coalesce(commands.payload->'prompt',commands.payload->'text') IS NOT DISTINCT FROM
                    coalesce(EXCLUDED.payload->'prompt',EXCLUDED.payload->'text') AND
                commands.payload - ARRAY['kind','id','version','cwd','resume','prompt','text','queue','turn_id'] =
                    EXCLUDED.payload - ARRAY['kind','id','version','cwd','resume','prompt','text','queue','turn_id'])
        RETURNING id`,
		machine, string(payload), key).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, store.ErrRequestConflict
	}
	return id, err
}

func (s *Store) FinishForMachine(ctx context.Context, machine string, id int64, output, failure string) error {
	raw := strings.ToValidUTF8(strings.ReplaceAll(output, "\x00", ""), "�")
	tag, err := s.pool.Exec(ctx, `UPDATE commands SET finished_at=now(),
		output = CASE WHEN payload->>'kind' IN ('handoff-scan','handoff-capture') THEN $5 ELSE $3 END,error=$4
		WHERE machine=$1 AND id=$2 AND claimed_at IS NOT NULL AND finished_at IS NULL`, machine, id, clean(output), clean(failure), raw)
	if err == nil && tag.RowsAffected() == 0 {
		return turnresult.ErrNotFound
	}
	return err
}

func (s *Store) ListTurnSummaries(ctx context.Context, ref store.Ref, turns []string) ([]turnresult.Update, error) {
	rows, err := s.pool.Query(ctx, `SELECT r.turn_id,r.body FROM turn_result_summaries r
		WHERE r.machine=$1 AND r.engine=$2 AND r.native_id=$3 AND r.turn_id=ANY($4::text[])
		AND NOT EXISTS (
			SELECT 1 FROM sessions s
			WHERE s.machine=r.machine AND s.engine=r.engine AND s.native_id=r.native_id AND s.owner<>''
		)
		ORDER BY r.turn_id`,
		ref.Machine, ref.Engine, ref.NativeID, turns)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []turnresult.Update
	for rows.Next() {
		var item turnresult.Update
		var body []byte
		if err = rows.Scan(&item.TurnID, &body); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(body, &item.Result); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) ForgetTurnResult(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM commands WHERE id=$1 AND payload->>'kind' IN ('turn_result','browse_dirs')`, id)
	return err
}

// CommandReceipt looks up the authenticated request within its original native session.
func (s *Store) CommandReceipt(ctx context.Context, ref store.Ref, key string) (store.SendReceipt, error) {
	var output, failure string
	var finished, stale bool
	var command store.Command
	err := s.pool.QueryRow(ctx, `SELECT output, error, finished_at IS NOT NULL,
        COALESCE(claimed_at, created_at) < now() - interval '`+commandTTL+`',
        payload->>'kind', coalesce(payload->>'engine',''), coalesce(payload->>'native_id',''),
        coalesce(payload->>'resume',''), coalesce((payload->>'fork')::boolean, false)
        FROM commands WHERE machine=$1 AND request_key=$2`,
		ref.Machine, key).Scan(&output, &failure, &finished, &stale,
		&command.Kind, &command.Engine, &command.NativeID, &command.Resume, &command.Fork)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && ((!finished && stale) || !command.MatchesReceipt(ref))) {
		return store.SendReceipt{State: store.SendUnknown}, nil
	}
	return store.CommandSendReceipt(output, failure, finished), err
}
