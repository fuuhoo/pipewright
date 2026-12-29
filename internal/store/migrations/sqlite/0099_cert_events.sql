-- 0099 cert_events:证书操作流水(这张证书被检查/签发/替换/发布过)。
-- 与审计流水分开:审计记的是「谁调了哪个接口」(管理员视角),这里记的是「这张证书发生了什么」
-- (证书操作员 cert.view 也要看:上次检查是什么时候、续期后有没有铺发成功)。
--   id          : uuid v4
--   cert_id     : FK → certificates.id,ON DELETE CASCADE —— 删证书时这些历史跟着走:
--                 它们只是那张证书的流水,留着只会指向一张不存在的证书。
--   kind        : check(检查) | issue(签发/续期) | replace(替换正文) | deploy(发布)
--   source      : auto(后台巡检/自动铺发) | manual(页面手动)
--   ok          : 1 = 这次动作一切正常;0 = 失败或需要人工处理
--   summary     : 一句话结论(人读)
--   detail      : 补充说明(原因、铺发结果)。**绝不写私钥、证书正文与用户指令正文**
--   not_after   : 这次动作之后的到期时间('' = 与到期无关的动作)
--   created_at  : 发生时间
CREATE TABLE IF NOT EXISTS cert_events (
    id         TEXT PRIMARY KEY,
    cert_id    TEXT NOT NULL,
    kind       TEXT NOT NULL,
    source     TEXT NOT NULL DEFAULT 'manual',
    ok         INTEGER NOT NULL DEFAULT 1,
    summary    TEXT NOT NULL DEFAULT '',
    detail     TEXT NOT NULL DEFAULT '',
    not_after  TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    FOREIGN KEY (cert_id) REFERENCES certificates (id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_cert_events_cert ON cert_events (cert_id, created_at);
