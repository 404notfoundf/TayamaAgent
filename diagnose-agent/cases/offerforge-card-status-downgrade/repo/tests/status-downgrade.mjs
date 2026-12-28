import assert from "node:assert/strict";
import { nextStatus } from "../web/srs.js";

// OfferForge 7abe871 修复了旧实现只升不降的问题；这里固定该历史回归。
assert.equal(nextStatus("✅", 0, 2), "❌");
assert.equal(nextStatus("🟡", 0, 2), "❌");
console.log("review status follows the latest result");
