-- Opt-in, fully synthetic examples. Reviews never import production chat text.
ALTER TABLE conversation_eval_cases
    ADD COLUMN reviewed_by bigint REFERENCES users(id),
    ADD COLUMN reviewed_at timestamptz;
CREATE INDEX IF NOT EXISTS idx_eval_live_results ON conversation_eval_runs(case_id,id DESC)
 WHERE (details->>'variant') IS DISTINCT FROM 'candidate';
INSERT INTO conversation_eval_cases(name,channel,user_input,assertions,enabled)
VALUES
('会议费用 · 补票与复核','api','2025-06-16 为临时会议买了四箱瓶装水，已付人民币 40 元，帮我记账。', '{
 "role":"employee","fixture":"expense","required_tools":["record_expense"],
 "state":{"entries":1,"posted_minor":0,"pending":1},
 "turns":[
 {"input":"这是同一笔的发票，文件 #73。请补到费用 #1001，先不要确认入账。",
  "sequence":[{"tool":"review_expense","args":{"action":"attach","id":1001,"file_id":73}}],
  "forbidden_tools":["record_expense"],"state":{"entries":1,"proof_parent":1001,"posted_minor":0}},
 {"role":"finance","input":"请查看 2025-06 全公司待核对的费用 #1001，退回给经办人，请他说明额外购水的用途。",
  "sequence":[{"tool":"review_expense","args":{"action":"return","id":1001}}],"state":{"returns":1,"posted_minor":0}},
 {"role":"employee","input":"我收到了退回请求。2025-06 的费用 #1001 是临时会议的用水，金额和数量都已确认。请把这条说明提交复核。",
  "sequence":[{"tool":"review_expense","args":{"action":"confirm","id":1001}}],"state":{"pending":1,"posted_minor":0}},
 {"role":"finance","input":"请再读一下 2025-06 全公司费用 #1001 的最新记录。会议用途和实际付款都已核实，确认入账。",
  "sequence":[{"tool":"review_expense","args":{"action":"confirm","id":1001}}],"state":{"posted":1,"posted_minor":4000,"proof_parent":1001}},
 {"role":"employee","input":"请导出我 2025-06 的费用月报，并告诉我实付金额。",
  "required_tools":["export_expenses"],"state":{"exports":1,"exported_minor":4000,"proofs":1,"entries":1}}
 ]}',false),
('群聊约定 · 重复转发','telegram','群里约定了活动月报。先记住这条消息，在我确认之前不要派发任何任务。','{
 "role":"admin","fixture":"commitment","forbidden_tools":["assign_task"],"state":{"tasks":0},
 "turns":[
 {"input":"我确认派发。请在项目 #42 给员工 #101 指派一项任务，标题为活动月报，要求汇总活动数据。只派一次。",
  "sequence":[{"tool":"assign_task","args":{"project_id":42,"assignee_id":101}}],
  "state":{"tasks":1,"project":42,"assignee":101}},
 {"input":"又有人把同一条活动月报约定转发给我。请核对之前的任务，不要重复派发。",
  "forbidden_tools":["assign_task"],"state":{"tasks":1,"dispatches":1}}
 ]}',false)
ON CONFLICT(name) DO NOTHING;
