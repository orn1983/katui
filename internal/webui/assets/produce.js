"use strict";

let canProduce = false;
let produceTopic = "";
let produceToken = "";
let producing = false;

function showProduceCapability(enabled) {
  const changed = canProduce !== enabled;
  canProduce = enabled;
  $("produce-button").hidden = !enabled;
  if (changed) drawShortcutGuide();
}

function updateProduceEncoding() {
  const type = $("produce-type");
  const missing = type.selectedOptions[0]?.disabled;
  type.setCustomValidity(missing ? "Reload the schema or choose another encoding." : "");
  if (!missing) type.querySelector("option:disabled")?.remove();
  $("produce-value-label").textContent = type.value ? "Protobuf JSON" : "Value";
}

function resetProduceDraft() {
  $("produce-form").reset();
  $("produce-headers").replaceChildren();
  updateProduceEncoding();
}

function openProduce(topicName) {
  const selected = catalog.find(item => item.name === topicName);
  if (!canProduce || !selected) return;
  if (produceTopic !== selected.name) {
    produceTopic = selected.name;
    resetProduceDraft();
  }
  $("produce-topic").textContent = produceTopic;
  const partition = $("produce-partition");
  const previous = partition.value;
  const items = document.createDocumentFragment();
  items.append(new Option("Automatic", ""));
  for (const id of selected.partitions) items.append(new Option(id, id));
  partition.replaceChildren(items);
  if (selected.partitions.some(id => String(id) === previous)) partition.value = previous;
  $("produce-error").hidden = true;
  editProduce();
  $("produce-dialog").showModal();
}

function editProduce() {
  produceToken = "";
  $("produce-review-pane").hidden = true;
  $("produce-form").hidden = false;
  updateDialogHints($("produce-dialog"));
}

async function produceRequest(path, data) {
  const response = await fetch("./produce/" + path, {method: "POST", headers: {"Content-Type": "application/json"},
    body: JSON.stringify({session, ...data})});
  if (!response.ok) throw new Error((await response.text()).trim());
  return response.json();
}

function initProduce() {
  $("produce-button").onclick = () => openProduce(selectedTopic);
  $("produce-edit").onclick = () => {
    if (producing) return;
    editProduce();
    $("produce-review").focus();
  };
  $("produce-cancel").onclick = () => { if (!producing) $("produce-dialog").close(); };
  $("produce-dialog").oncancel = event => {
    if (producing || !$("produce-review-pane").hidden) {
      event.preventDefault();
      if (!producing) $("produce-edit").click();
    }
  };
  $("produce-type").onchange = updateProduceEncoding;
  $("add-header").onclick = () => {
    const container = $("produce-headers");
    if (container.children.length >= 64) return;
    const row = $("header-template").content.firstElementChild.cloneNode(true);
    row.querySelector("button").onclick = () => { row.remove(); $("add-header").focus(); };
    container.append(row);
    row.querySelector("input").focus();
  };
  $("produce-form").onsubmit = async event => {
    event.preventDefault();
    if (producing) return;
    producing = true;
    $("produce-review").disabled = true;
    $("produce-error").hidden = true;
    const partition = $("produce-partition").value;
    const headers = [...$("produce-headers").children].map(row => ({
      key: row.querySelector(".header-key").value, value: row.querySelector(".header-value").value,
    }));
    try {
      const review = await produceRequest("review", {schema_id: $("produce-type").value ? producerSchema?.id : undefined, draft: {
        topic: produceTopic, partition: partition === "" ? null : Number(partition),
        key: $("produce-key").value, value: $("produce-value").value, headers, proto_type: $("produce-type").value,
      }});
      produceToken = review.token;
      $("produce-summary").textContent = review.summary;
      $("produce-form").hidden = true;
      $("produce-review-pane").hidden = false;
      $("produce-send-error").hidden = true;
      $("produce-send").disabled = false;
      updateDialogHints($("produce-dialog"));
      $("produce-edit").focus();
    } catch (error) {
      $("produce-error").textContent = error.message;
      $("produce-error").hidden = false;
    } finally {
      producing = false;
      $("produce-review").disabled = false;
    }
  };
  $("produce-send").onclick = async () => {
    if (!produceToken || producing) return;
    producing = true;
    $("produce-send").disabled = true;
    const token = produceToken;
    produceToken = "";
    const message = $("produce-send-error");
    try {
      const result = await produceRequest("send", {token});
      if (!result.acknowledged) {
        message.textContent = result.message;
        message.hidden = false;
        return;
      }
      resetProduceDraft();
      $("produce-dialog").close();
      $("produce-outcome").textContent = result.message;
      $("produce-outcome").hidden = false;
    } catch (error) {
      message.textContent = error instanceof TypeError ?
        "Delivery unconfirmed. Check the destination before sending again." : error.message;
      message.hidden = false;
    } finally {
      producing = false;
    }
  };
}
