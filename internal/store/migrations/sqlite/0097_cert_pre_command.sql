-- 0097 cert_pre_command:证书发布落点的「发布前指令」。
--
-- 发布落点此前只有发布后指令(post_command,如 nginx reload),而「先备份原来的证书 / 先停写」
-- 这类动作没有落点 —— 用户只能在 reload 里自己拼,或在目标机上另想办法。本列与 post_command
-- 同形同纪律:完全由用户填写、留空 = 一条命令都不跑、平台绝不发明命令;区别只在执行时机 ——
-- 在证书与私钥落位**之前**先跑,失败即中止该落点的发布,旧文件原样保留。
--
--   pre_command : **发布前指令**,可空,默认 ''。供「备份原有证书」等动作;执行形态与
--                 post_command 逐字同形(sh -c + set -e,不把用户文本拼进脚本)。

ALTER TABLE cert_deployments ADD COLUMN pre_command TEXT NOT NULL DEFAULT '';
