import type { PeakCalendar, PeakHolidaySyncResult, PeakTerms, PreviewResult } from "../peak";
import { apiRequest, apiResponse, sendJson } from "./request";

// 条款不在这一组里：它挂在「模型 × 上游」关联上，随 model-providers 的增改走
// （见 createModelProvider / updateModelProvider 的 peak 字段）。这里只有全局的
// 工作日日历，以及"拿一份还没保存的条款预览时间轴"。

/** 读全局日历。未配置过时后端直接返回默认日历，不会给 null。 */
export async function getPeakCalendar(): Promise<PeakCalendar> {
  return apiRequest("/peak-calendar");
}

/**
 * 整份覆盖全局日历。
 *
 * 校验失败时后端回的是 HTTP 200 + code 400，message 里点名了是哪一处
 * （"invalid timezone ..."）；apiRequest 会把它原样抛出，界面**必须**直接
 * 显示这句话，不要用"保存失败"盖掉——它是唯一能定位问题的信息。
 */
export async function updatePeakCalendar(cal: PeakCalendar): Promise<PeakCalendar> {
  return sendJson("/peak-calendar", "PUT", cal);
}

/**
 * 回放未来 days 天，返回合并后的时间轴区间与**判定所用的时区**。
 *
 * 传的是**尚未保存**的条款：想先看清效果再决定存不存。日历取的是已保存的
 * 那一份（预览要在关联编辑器里做，那里没有日历的编辑权），因此响应回传时区，
 * 调用方才能按正确的时区渲染时刻。days 由后端限制在 1..31，超界会回 code 400。
 */
export async function previewPeakTerms(terms: PeakTerms, days = 7): Promise<PreviewResult> {
  return sendJson(`/peak-calendar/preview?days=${days}`, "POST", terms);
}

/**
 * 同步后返回已落盘的日历。上游失败时 HTTP 502 的原因只在 message 中，
 * 即使没有 JSON 响应头也要尝试读信封，不能套用通用的 HTTP 错误格式和截断规则。
 */
export async function syncPeakHolidays(year: number): Promise<PeakHolidaySyncResult> {
  const response = await apiResponse(`/peak-calendar/holidays/sync?year=${year}`, { method: "POST" });

let body: { code?: number; message?: string; data?: PeakHolidaySyncResult } | null = null;
  try {
    body = await response.json();
  } catch {
    body = null; // 网关之类返回的非 JSON 响应，落到下面的兜底文案
  }

  const fallback = `API request failed: ${response.status} ${response.statusText}`;
  if (!body) {
    throw new Error(fallback);
  }
  if (body.code !== 200) {
    throw new Error(body.message || fallback);
  }
  if (!body.data) {
    // code 200 却没带 data 是服务端的 bug。此时 message 通常是 "ok"/"success"，
    // 拿它当错误文案只会把人带偏，宁可回退到状态码
    throw new Error(fallback);
  }
  return body.data;
}
