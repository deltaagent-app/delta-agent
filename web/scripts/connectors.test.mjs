// The mock connection catalogue stands in for the server: every text a
// person reads carries the `_msg` the server would send, naming a server.*
// message of en.json whose English is the mock's own. A mock text that
// drifted from internal/connectors/catalog.go fails here.

import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { MOCK_CONNECTOR_CATALOG } from "../src/lib/mockConnectorCatalog.ts";

const catalogue = JSON.parse(readFileSync(new URL("../src/i18n/messages/en.json", import.meta.url), "utf8"));

test("the mock catalogue's texts carry the server's messages", () => {
  const problems = [];
  const check = (where, english, msg) => {
    if (!english) {
      if (msg) problems.push(`${where}: a message for an empty text`);
      return;
    }
    if (!msg) return problems.push(`${where}: no message`);
    const entry = catalogue[msg.code];
    if (!msg.code.startsWith("server.connectors.") || !entry) {
      return problems.push(`${where}: ${msg.code} is not in en.json`);
    }
    if (entry.defaultMessage !== english) {
      problems.push(`${where}: ${msg.code} says ${JSON.stringify(entry.defaultMessage)}, the mock ${JSON.stringify(english)}`);
    }
  };
  for (const template of MOCK_CONNECTOR_CATALOG.templates) {
    check(`${template.id} category`, template.category, template.category_msg);
    check(`${template.id} summary`, template.summary, template.summary_msg);
    check(`${template.id} about`, template.about, template.about_msg);
    for (const method of template.methods) {
      const where = `${template.id}/${method.id}`;
      check(`${where} label`, method.label, method.label_msg);
      check(`${where} summary`, method.summary, method.summary_msg);
      check(`${where} note`, method.note, method.note_msg);
      assert.equal(method.description_msg, undefined, `${where}: the description stays English`);
      for (const field of method.fields) {
        check(`${where} ${field.key} label`, field.label, field.label_msg);
        check(`${where} ${field.key} hint`, field.hint, field.hint_msg);
        for (const option of field.options ?? []) {
          check(`${where} ${field.key} option ${option.value}`, option.label, option.label_msg);
        }
      }
      method.steps.forEach((step, index) => check(`${where} step ${index + 1}`, step.text, step.text_msg));
    }
  }
  assert.deepEqual(problems, []);
});
