-- What a briefing offers to do in one request, with the findings it rests on.
ALTER TABLE agent_briefings ADD COLUMN IF NOT EXISTS action_json jsonb;
