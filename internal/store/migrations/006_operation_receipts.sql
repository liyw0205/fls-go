ALTER TABLE operations ADD COLUMN code TEXT NOT NULL DEFAULT '' CHECK(length(code) <= 64);
ALTER TABLE operations ADD COLUMN message TEXT NOT NULL DEFAULT '' CHECK(length(message) <= 2048);
CREATE UNIQUE INDEX operations_principal_id ON operations(principal,id);

CREATE TABLE operation_requests (
    principal TEXT NOT NULL CHECK(length(principal) > 0),
    request_id TEXT NOT NULL CHECK(length(request_id) = 32 AND request_id NOT GLOB '*[^0-9a-f]*'),
    operation_id TEXT NOT NULL,
    original INTEGER NOT NULL CHECK(original IN (0,1)),
    created_at TEXT NOT NULL,
    PRIMARY KEY(principal,request_id),
    FOREIGN KEY(principal,operation_id) REFERENCES operations(principal,id) ON DELETE RESTRICT
) STRICT;
CREATE INDEX operation_requests_operation ON operation_requests(operation_id);
CREATE UNIQUE INDEX operation_requests_original ON operation_requests(operation_id) WHERE original = 1;

INSERT INTO operation_requests(principal,request_id,operation_id,original,created_at)
SELECT principal,idempotency_key,id,1,created_at FROM operations;

CREATE TRIGGER operation_requests_immutable BEFORE UPDATE ON operation_requests BEGIN
    SELECT RAISE(ABORT,'operation request identities are immutable');
END;
CREATE TRIGGER operation_requests_no_delete BEFORE DELETE ON operation_requests BEGIN
    SELECT RAISE(ABORT,'operation request identities belong to the original receipt');
END;
