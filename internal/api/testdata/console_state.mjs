// node internal/api/testdata/console_state.mjs <Chrome 或 Edge 可执行文件>
// 使用独立浏览器目录和离线页面，不连接本机服务，也不接触 HID。
import {readFileSync, writeFileSync, mkdtempSync, rmSync} from "node:fs";
import {tmpdir} from "node:os";
import {join} from "node:path";
import {pathToFileURL} from "node:url";
import {execFileSync} from "node:child_process";
import assert from "node:assert/strict";

const dir=mkdtempSync(join(tmpdir(),"yogod-console-"));
try {
  const page=readFileSync(new URL("../console.html", import.meta.url),"utf8");
  const script=`
    let dispatch;
    window.EventSource=class {
      addEventListener(kind,fn){ if(kind==="state") dispatch=fn; }
    };
    go("system");
    connect();
    const cases=[
      [{connected:false}, {}, "设备已断开"],
      [{awake:false}, {}, "键盘未应答"],
      [{shared:true}, {error:"暂停"}, "HUB 占用，已暂停发送"],
      [{}, {error:"写入失败"}, "应用失败：写入失败"],
      [{}, {pending:true}, "等待设备应用"],
      [{restoreNote:"背光还原没完成，回读失败"}, {}, "点阵已应用，背光还原没完成，回读失败"],
      [{}, {}, "已应用"]
    ];
    for (const [device,output,want] of cases) {
      dispatch({data:JSON.stringify({device:{connected:true,awake:true,...device},output,pomodoro:{phase:"idle"},kbEffect:-2})});
      if ($("dvOutput").textContent!==want || !$("dvOutput").getClientRects().length)
        throw Error("输出显示不符 "+$("dvOutput").textContent);
    }
    document.body.dataset.regression="passed";
  `;
  const file=join(dir,"console.html");
  writeFileSync(file,page.replace(/\(async function init\(\)\{[\s\S]*?\}\)\(\);/,()=>script));
  const html=execFileSync(process.argv[2],["--headless","--disable-gpu","--no-first-run","--disable-background-networking",
    "--user-data-dir="+join(dir,"profile"),"--dump-dom",pathToFileURL(file).href],
    {encoding:"utf8",windowsHide:true,timeout:30000,maxBuffer:4000000});
  assert.ok(/<body[^>]*data-regression="passed"/.test(html), "控制台设备状态渲染失败");
  console.log("PASS console.html: 7 visible DOM states including partial restore and recovery via SSE handler");
} finally {
  rmSync(dir,{recursive:true,force:true,maxRetries:5,retryDelay:200});
}
