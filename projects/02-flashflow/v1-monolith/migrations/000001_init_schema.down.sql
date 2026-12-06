-- 回滚 FlashFlow V1 核心业务表（按外键依赖逆序删除）
DROP TABLE IF EXISTS orders;
DROP TABLE IF EXISTS inventory;
DROP TABLE IF EXISTS products;
DROP TABLE IF EXISTS users;
