CREATE TABLE operation_confirmations (
    id TEXT PRIMARY KEY NOT NULL CHECK(length(id)=32 AND id NOT GLOB '*[^0-9a-f]*'),
    principal TEXT NOT NULL CHECK(length(principal) BETWEEN 1 AND 200),
    intent_hash TEXT NOT NULL CHECK(length(intent_hash)=64 AND intent_hash NOT GLOB '*[^0-9a-f]*'),
    expires_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL CHECK(expires_at-created_at=120),
    operation_id TEXT,
    FOREIGN KEY(principal,operation_id) REFERENCES operations(principal,id)
) STRICT;
CREATE INDEX operation_confirmations_expiry ON operation_confirmations(expires_at) WHERE operation_id IS NULL;
CREATE TRIGGER operation_confirmations_single_claim BEFORE UPDATE ON operation_confirmations
WHEN OLD.operation_id IS NOT NULL OR NEW.operation_id IS NULL
OR NEW.id IS NOT OLD.id OR NEW.principal IS NOT OLD.principal
OR NEW.intent_hash IS NOT OLD.intent_hash OR NEW.expires_at IS NOT OLD.expires_at
OR NEW.created_at IS NOT OLD.created_at BEGIN
    SELECT RAISE(ABORT,'confirmation identity and consumption are immutable');
END;
CREATE TRIGGER operation_confirmations_retained BEFORE DELETE ON operation_confirmations
WHEN OLD.operation_id IS NOT NULL BEGIN
    SELECT RAISE(ABORT,'consumed confirmation evidence is retained');
END;
