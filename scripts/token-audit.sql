-- Read-only token audit for ARTEX (PostgreSQL).
-- Run: docker exec -i artex-db psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -P pager=off -f - < scripts/token-audit.sql
--
-- Sources:
--   llm_usage  : one row per LLM call (input_tokens INCLUDES cache_read, see
--                norma llm/anthropic.go & openai_responses.go comments).
--   activity   : kind='usage' rows are CUMULATIVE per agent session, so the
--                per-session total prompt tokens is the last row's input_tokens.

\echo '== 1. Totals and cache hit ratio by worker (llm_usage, per call) =='
SELECT worker,
       count(*) AS calls,
       sum(input_tokens) AS input_tokens,
       sum(cache_read) AS cache_read,
       round(100.0 * sum(cache_read) / NULLIF(sum(input_tokens), 0), 1) AS cache_hit_pct,
       sum(output_tokens) AS output_tokens,
       round(avg(input_tokens)) AS avg_input_per_call,
       round(100.0 * sum(output_tokens) / NULLIF(sum(input_tokens), 0), 2) AS output_pct
FROM llm_usage
GROUP BY worker
ORDER BY input_tokens DESC;

\echo '== 2. Per task / model =='
SELECT task_id, exploration_id, model,
       count(*) AS calls,
       sum(input_tokens) AS input_tokens,
       round(100.0 * sum(cache_read) / NULLIF(sum(input_tokens), 0), 1) AS cache_hit_pct,
       min(ts) AS first_call, max(ts) AS last_call
FROM llm_usage
GROUP BY 1, 2, 3
ORDER BY input_tokens DESC
LIMIT 15;

\echo '== 3. Agent sessions: turns, fixed prefix vs replayed context =='
-- Cumulative input resets when a new session starts (value drops).
WITH u AS (
  SELECT exploration_id, worker, id, input_tokens, output_tokens, cache_read_tokens,
         LAG(input_tokens) OVER (PARTITION BY exploration_id, worker ORDER BY id) AS prev_in
  FROM activity
  WHERE kind = 'usage' AND input_tokens IS NOT NULL
), s AS (
  SELECT u.*,
         SUM(CASE WHEN prev_in IS NOT NULL AND input_tokens < prev_in THEN 1 ELSE 0 END)
           OVER (PARTITION BY exploration_id, worker ORDER BY id) AS sess
  FROM u
), numbered AS (
  SELECT s.*, ROW_NUMBER() OVER (PARTITION BY exploration_id, worker, sess ORDER BY id) AS rn
  FROM s
), sess AS (
  SELECT exploration_id, worker, sess,
         COUNT(*) AS turns,
         MIN(input_tokens) FILTER (WHERE rn = 1) AS first_in,
         MAX(input_tokens) AS total_prompt_tokens,
         MAX(cache_read_tokens) AS total_cache_read
  FROM numbered
  GROUP BY 1, 2, 3
)
SELECT exploration_id, worker, sess, turns, first_in, total_prompt_tokens,
       round((total_prompt_tokens - first_in)::numeric / GREATEST(turns - 1, 1)) AS avg_replayed_per_turn,
       round(100.0 * first_in / NULLIF(total_prompt_tokens, 0), 1) AS prefix_share_pct,
       round(100.0 * total_cache_read / NULLIF(total_prompt_tokens, 0), 1) AS cache_pct
FROM sess
ORDER BY total_prompt_tokens DESC;

\echo '== 4. Tool calls by tool (what the agents spend turns on) =='
SELECT tool, count(*) AS calls,
       round(100.0 * count(*) / sum(count(*)) OVER (), 1) AS pct
FROM activity
WHERE kind = 'tool_use' AND tool IS NOT NULL
GROUP BY 1
ORDER BY calls DESC
LIMIT 25;

\echo '== 5. Context-graph / history retrieval share =='
WITH t AS (SELECT tool FROM activity WHERE kind = 'tool_use' AND tool IS NOT NULL)
SELECT count(*) AS all_calls,
       count(*) FILTER (WHERE tool IN (
         'get_worker_trace','search_all_worker_traces','get_worker_output','node_detail',
         'graph_overview','list_facts','list_findings','list_assets','list_goals',
         'list_untested_assets','expand_digest'
       )) AS retrieval_calls,
       round(100.0 * count(*) FILTER (WHERE tool IN (
         'get_worker_trace','search_all_worker_traces','get_worker_output','node_detail',
         'graph_overview','list_facts','list_findings','list_assets','list_goals',
         'list_untested_assets','expand_digest'
       )) / GREATEST(count(*), 1), 1) AS retrieval_pct
FROM t;

\echo '== 6. Exact duplicate tool calls (same tool + same arguments) =='
WITH calls AS (
  SELECT exploration_id, tool, left(detail, 400) AS arg, count(*) AS n
  FROM activity
  WHERE kind = 'tool_use' AND tool IS NOT NULL
  GROUP BY 1, 2, 3
)
SELECT COALESCE(SUM(n - 1) FILTER (WHERE n > 1), 0) AS extra_calls,
       COALESCE(SUM(n) FILTER (WHERE n > 1), 0) AS calls_in_duplicate_groups,
       count(*) FILTER (WHERE n > 1) AS duplicate_groups
FROM calls;

\echo '== 6b. Duplicate tool calls by tool =='
WITH calls AS (
  SELECT exploration_id, tool, left(detail, 400) AS arg, count(*) AS n
  FROM activity
  WHERE kind = 'tool_use' AND tool IS NOT NULL
  GROUP BY 1, 2, 3
)
SELECT tool, count(*) FILTER (WHERE n > 1) AS dup_groups,
       COALESCE(SUM(n - 1) FILTER (WHERE n > 1), 0) AS extra_calls
FROM calls
GROUP BY 1
HAVING COALESCE(SUM(n - 1) FILTER (WHERE n > 1), 0) > 0
ORDER BY extra_calls DESC;

\echo '== 7. Tool output volume by tool (chars / 3.5 ~ tokens) =='
SELECT tool, count(*) AS results,
       round(avg(length(detail))) AS avg_chars,
       round(sum(length(detail)) / 3.5) AS approx_tokens_total
FROM activity
WHERE kind = 'tool_result' AND tool IS NOT NULL
GROUP BY 1
ORDER BY sum(length(detail)) DESC NULLS LAST
LIMIT 15;

\echo '== 8. Cache-read distribution and uncached prompt per worker =='
SELECT worker,
       round(percentile_cont(0.25) WITHIN GROUP (ORDER BY cache_read)) AS cr_p25,
       round(percentile_cont(0.5)  WITHIN GROUP (ORDER BY cache_read)) AS cr_p50,
       round(percentile_cont(0.75) WITHIN GROUP (ORDER BY cache_read)) AS cr_p75,
       round(percentile_cont(0.9)  WITHIN GROUP (ORDER BY cache_read)) AS cr_p90,
       round(percentile_cont(0.5)  WITHIN GROUP (ORDER BY input_tokens - cache_read)) AS uncached_p50
FROM llm_usage
GROUP BY worker;

\echo '== 9. Cache hit by gap since previous call (rules out TTL as main cause) =='
WITH s AS (
  SELECT id, worker, input_tokens, cache_read,
         EXTRACT(EPOCH FROM (ts - LAG(ts) OVER (PARTITION BY worker ORDER BY id))) AS gap_s
  FROM llm_usage
)
SELECT worker,
       CASE WHEN gap_s < 15 THEN '<15s'
            WHEN gap_s < 60 THEN '15-60s'
            WHEN gap_s < 300 THEN '1-5m'
            ELSE '>5m' END AS gap_bucket,
       count(*) AS calls,
       round(avg(input_tokens)) AS avg_in,
       round(100.0 * sum(cache_read) / NULLIF(sum(input_tokens), 0), 1) AS hit_pct
FROM s
WHERE gap_s IS NOT NULL
GROUP BY 1, 2
ORDER BY 1, 2;
