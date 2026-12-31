import { describe, test, expect } from "vitest";
import { splitSidebarSections, runSidebarSections } from "../src/session-sections.js";
const run=(id,extra={})=>({id,title:id,shared:true,runId:`r-${id}`,runStatus:"waiting",runTaskId:"loop-task",runCreatedAt:"2026-12-01",runActionable:true,...extra});
describe("real API run attention sections",()=>{
 test("uses creation time and stable tie break and retains older pending",()=>{
  const rows=[run("old",{updatedAt:"2026-12-31"}),run("z",{runCreatedAt:"2026-12-02"}),run("a",{runCreatedAt:"2026-12-02"})];
  const result=runSidebarSections(rows);
  expect(result.actionable.map(s=>s.id)).toEqual(["a"]);
  expect(result.history.map(s=>s.id)).toEqual(["z","old"]);
  expect(runSidebarSections([...rows].reverse())).toEqual(result);
 });
 test("only server flags confer priority, not running status or imagined gate actor",()=>{
  const result=runSidebarSections([run("running",{runActionable:false,runStatus:"running",messageCount:0}),run("operated",{runActionable:false,runOperated:true}),run("terminal",{runStatus:"succeeded",runOperated:true})]);
  expect(result.actionable).toEqual([]);expect(result.operated.map(s=>s.id)).toEqual(["operated"]);expect(result.history).toHaveLength(2);
 });
 test("scopes task identity by project and workflow, missing tasks remain independent",()=>{
  expect(runSidebarSections([run("p1"),run("p2",{projectId:"dp"}),run("w2",{workflowId:"other"}),run("none",{runTaskId:""})]).actionable).toHaveLength(4);
 });
 test("split honors archive, tabs, membership and search, excludes pins and duplicate project rows",()=>{
  const rows=[run("pending"),run("old"),run("pinned"),run("archive",{archived:true}),run("scheduled",{source:"scheduled"}),{id:"chat",title:"chat"}];
  const split=opts=>splitSidebarSections(rows,[],{groupRuns:true,...opts});
  const result=split({bucket:"personal",pinned:["pinned"]});
  expect(result.pinnedSessions.map(s=>s.id)).toEqual(["pinned"]);
  expect(result.groups.flatMap(g=>g.sessions.map(s=>s.id))).toEqual(["chat"]);
  expect([...result.runs.actionable,...result.runs.history].map(s=>s.id).sort()).toEqual(["old","pending"]);
  expect(split({archived:true}).runs.history.map(s=>s.id)).toEqual(["archive"]);
  expect(split({mineOnly:true,currentUserId:999}).runs.actionable).toEqual([]);
  expect(split({query:"old"}).runs.actionable.map(s=>s.id)).toEqual(["old"]);
  expect(split({activeId:"pending"}).runs.history.some(s=>s.id==="pending")).toBe(true);
 });
});
