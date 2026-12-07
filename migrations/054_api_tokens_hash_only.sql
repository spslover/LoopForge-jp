-- 054: 访问密钥只保存哈希（删除 api_tokens.sealed_token）
--
-- 说明：
-- - 051 曾为访问密钥保存一份加密副本，供“访问密钥”页面重新取回明文。
--   取回接口已删除，平台只保存 token_hash（SHA-256），明文仅在创建时返回一次。
-- - 本脚本删除 sealed_token 列及其中的全部密文。已有密钥照常可用（校验只看
--   token_hash），只是不能再从页面取回；需要明文时请新建密钥。
-- - 列不存在时什么也不做，可重复执行。

SET @api_tokens_hash_only_ddl = IF(
 (SELECT COUNT(*) FROM information_schema.columns
  WHERE table_schema=DATABASE() AND table_name='api_tokens' AND column_name='sealed_token')>0,
 'ALTER TABLE api_tokens DROP COLUMN sealed_token',
 'SELECT 1');
PREPARE api_tokens_hash_only_stmt FROM @api_tokens_hash_only_ddl;
EXECUTE api_tokens_hash_only_stmt;
DEALLOCATE PREPARE api_tokens_hash_only_stmt;
