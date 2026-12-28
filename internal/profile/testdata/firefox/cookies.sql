PRAGMA user_version=17;
CREATE TABLE moz_cookies(id, originAttributes, name, value, host, path, expiry, lastAccessed, creationTime, isSecure, isHttpOnly, inBrowserElement, sameSite, schemeMap, isPartitionedAttributeSet, updateTime);
INSERT INTO moz_cookies VALUES(1, '', 'lax', 'v-lax', 'mail.example.com', '/', 1824357379778, 1798437379778799, 1798437379778799, 1, 0, 0, 1, 2, 0, 1798437379778799);
INSERT INTO moz_cookies VALUES(2, '', 'none', 'v-none', '.example.com', '/', 1824357379778, 1798437379778725, 1798437379778725, 1, 1, 0, 0, 2, 0, 1798437379778725);
INSERT INTO moz_cookies VALUES(3, '', 'o', 'v-other', '.other.net', '/', 1824357379778, 1798437379778952, 1798437379778952, 1, 0, 0, 1, 2, 0, 1798437379778952);
INSERT INTO moz_cookies VALUES(4, '', 'strict', 'zażółć', 'mail.example.com', '/', 1824357379778, 1798437379778835, 1798437379778835, 0, 0, 0, 2, 1, 0, 1798437379778835);
INSERT INTO moz_cookies VALUES(5, '^partitionKey=%28https%2Ctop.test%29', 'part', 'v-part', 'mail.example.com', '/', 1824357379778, 1798437379778940, 1798437379778940, 1, 0, 0, 0, 2, 1, 1798437379778940);
INSERT INTO moz_cookies VALUES(6, '', 'unset', 'v-unset', 'mail.example.com', '/', 1824357379778, 1798437379778898, 1798437379778898, 1, 0, 0, 256, 2, 0, 1798437379778898);
INSERT INTO moz_cookies VALUES(7, '^userContextId=2', 'box', 'v-container', 'mail.example.com', '/', 1824357379778, 1798437379778930, 1798437379778930, 1, 0, 0, 1, 2, 0, 1798437379778930);
