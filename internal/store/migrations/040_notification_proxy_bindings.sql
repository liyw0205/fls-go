-- Keep existing HTTP channels on their previous route when removing the global setting.
UPDATE notification_channels
SET proxy_id = p.id
FROM settings AS s JOIN proxies AS p ON p.id = json_extract(s.value_json, '$.proxy_bindings.notify')
WHERE s.singleton = 1 AND p.type != 'github'
  AND notification_channels.channel NOT IN ('smtp', 'bot') AND notification_channels.proxy_id = '';

UPDATE settings SET value_json = json_remove(value_json, '$.proxy_bindings.notify'), revision = revision + 1
WHERE singleton = 1 AND json_type(value_json, '$.proxy_bindings.notify') IS NOT NULL;
