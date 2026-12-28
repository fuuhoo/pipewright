-- 0098 cert_settings:证书每日自动检查时间单例配置(id=1)。
-- 后台到期监控每天在 check_time(服务器本地时间,HH:MM)扫一遍全部证书并续期;
-- 默认 09:00。页面上的「立即检查」不受此时间限制,随时可用。
CREATE TABLE IF NOT EXISTS cert_settings (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    check_time TEXT NOT NULL DEFAULT '09:00',
    updated_at TEXT NOT NULL DEFAULT ''
);
INSERT OR IGNORE INTO cert_settings (id, check_time, updated_at) VALUES (1, '09:00', '');
