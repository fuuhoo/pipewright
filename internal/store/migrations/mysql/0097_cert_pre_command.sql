-- 0097 cert_pre_command(MySQL):证书发布落点的「发布前指令」。
-- 语义与 sqlite 版一致;详情见 sqlite/0097_cert_pre_command.sql 的头注释。

ALTER TABLE cert_deployments ADD COLUMN pre_command TEXT NOT NULL DEFAULT ('');
