import { expect, it } from "vitest";
import { niceMax } from "./charts";

it("rounds the axis up to a value with a whole-number middle", () => {
  expect([1, 2, 3, 5, 10, 11, 35, 60, 61, 1761].map(niceMax)).toEqual([2, 2, 4, 6, 10, 20, 40, 60, 100, 2000]);
});
