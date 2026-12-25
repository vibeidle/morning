(() => {
  function requestID() {
    const bytes = crypto.getRandomValues(new Uint8Array(16));
    let timestamp = Date.now();
    for (let index = 5; index >= 0; index--) { bytes[index] = timestamp % 256; timestamp = Math.floor(timestamp / 256); }
    bytes[6] = (bytes[6] & 15) | 112; bytes[8] = (bytes[8] & 63) | 128;
    const hex = Array.from(bytes, value => value.toString(16).padStart(2, "0")).join("");
    return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
  }
  const table = "/Plugins/local-todo/items.data";
  const notice = document.querySelector("#notice");
  const items = document.querySelector("#items");
  const refresh = async () => {
    notice.textContent = "Loading items…";
    try {
      const definition = await morning.call("status_field", { table });
      const statusField = definition.fields[0];
      const result = await morning.call("list_items", { table, fields: ["Task", statusField.id, "Source message"] });
      const fieldKey = (f) => (typeof f === "string" ? f : f.name);
      const fieldID = (f) => (typeof f === "string" ? f : f.id);
      const [taskField, statusCol, messageField] = result.fields;
      const taskKey = fieldKey(taskField), statusKey = fieldKey(statusCol), messageKey = fieldKey(messageField);
      const taskID = fieldID(taskField), statusID = fieldID(statusCol);
      items.replaceChildren();
      for (const row of result.items) {
        const article = document.createElement("article");
        const task = row.values[taskKey];
        const status = document.createElement("select"); status.setAttribute("aria-label", `Status: ${task}`);
        for (const value of statusField.config.options) { const option = document.createElement("option"); option.value = value.name; option.textContent = value.name; option.selected = value.id === row.values[statusKey]; status.append(option); }
        const text = document.createElement("input"); text.value = task; text.setAttribute("aria-label", `Task: ${task}`);
        let source;
        if (row.values[messageKey]) {
          source = document.createElement("button"); source.className = "source"; source.textContent = "Open source message"; source.setAttribute("aria-label", `Source: ${task}`);
          source.onclick = () => morning.openMessage(row.values[messageKey]).catch(error => { notice.textContent = error.message; });
        }
        const save = document.createElement("button"); save.textContent = "Save";
        save.onclick = async () => {
          save.disabled = true; notice.textContent = "Saving…";
          try {
            const selected = statusField.config.options.find(option => option.name === status.value);
            const set = {}, expect = {};
            for (const [id, key, value] of [[taskID, taskKey, text.value], [statusID, statusKey, selected.id]]) {
              if (row.values[key] !== value) { set[id] = value; expect[id] = row.values[key]; }
            }
            if (!Object.keys(set).length) { notice.textContent = "No changes"; return; }
            const receipt = await morning.call("save_item", { table, requestID: requestID(), updates: [{ row: row.rowID, set, expect }] });
            if (!receipt.committed) throw new Error("Write did not commit; inspect its receipt before retrying.");
            await refresh(); notice.textContent = "Saved";
          } catch (error) { notice.textContent = `Not saved: ${error.message}. Refresh before retrying.`; }
          finally { save.disabled = false; }
        };
        article.append(text, status, save);
        if (source) article.append(source);
        items.append(article);
      }
      notice.textContent = `${result.items.length} items`;
    } catch (error) { notice.textContent = `Not loaded: ${error.message}`; }
  };
  document.querySelector("#refresh").addEventListener("click", refresh);
  refresh();
})();
