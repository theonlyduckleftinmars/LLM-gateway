-- KEYS: feature spend, target spend. ARGV: micros, feature cap, target cap, ttl seconds.
-- Returns 0 on success, 1 when the feature is full, 2 when the target is full.
local micros = tonumber(ARGV[1])
local fs = tonumber(redis.call('GET', KEYS[1])) or 0
local ts = tonumber(redis.call('GET', KEYS[2])) or 0
local fc = tonumber(ARGV[2])
local tc = tonumber(ARGV[3])
if fs >= fc or fs + micros > fc then return 1 end
if ts >= tc or ts + micros > tc then return 2 end
for i = 1, 2 do
  redis.call('INCRBY', KEYS[i], micros)
  redis.call('EXPIRE', KEYS[i], tonumber(ARGV[4]))
end
return 0
