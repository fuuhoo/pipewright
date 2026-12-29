-- 0099 cert_events(MySQL):证书操作流水,详见 sqlite 同序注释。

CREATE TABLE IF NOT EXISTS cert_events (
    id         VARCHAR(64) PRIMARY KEY,
    cert_id    VARCHAR(64) NOT NULL,
    kind       VARCHAR(32) NOT NULL,
    source     VARCHAR(16) NOT NULL DEFAULT 'manual',
    ok         TINYINT NOT NULL DEFAULT 1,
    summary    VARCHAR(512) NOT NULL DEFAULT '',
    detail     TEXT NOT NULL DEFAULT (''),
    not_after  VARCHAR(32) NOT NULL DEFAULT '',
    created_at VARCHAR(32) NOT NULL,
    FOREIGN KEY (cert_id) REFERENCES certificates (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
CREATE INDEX idx_cert_events_cert ON cert_events (cert_id, created_at);
