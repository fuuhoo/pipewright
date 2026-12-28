-- 0098 cert_settings(MySQL):证书每日自动检查时间单例配置(id=1),默认 09:00。
CREATE TABLE IF NOT EXISTS cert_settings (
    id         INT PRIMARY KEY CHECK (id = 1),
    check_time VARCHAR(5) NOT NULL DEFAULT '09:00',
    updated_at VARCHAR(32) NOT NULL DEFAULT ''
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
INSERT IGNORE INTO cert_settings (id, check_time, updated_at) VALUES (1, '09:00', '');
