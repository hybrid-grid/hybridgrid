'use strict';

const form = document.querySelector('#service');
const role = form.elements.role;
const feedback = document.querySelector('#feedback');

function showFields() {
  const worker = role.value === 'worker';
  document.querySelector('#worker-fields').hidden = !worker;
  document.querySelector('#coordinator-fields').hidden = worker;
  for (const name of ['coordinator', 'token', 'limit', 'consent']) {
    form.elements[name].required = worker;
    form.elements[name].disabled = !worker;
  }
}
role.addEventListener('change', showFields);
showFields();
form.addEventListener('submit', async (event) => {
  event.preventDefault();
  const action = event.submitter?.value ?? 'start';
  const body = new URLSearchParams(new FormData(form));
  body.set('action', action);
  feedback.hidden = true;
  for (const button of form.querySelectorAll('button')) button.disabled = true;
  try {
    const response = await fetch('/service', { method: 'POST', body });
    const data = await response.json();
    if (!response.ok || data.error) throw new Error(data.error ?? 'Could not update the service.');
    location.reload();
  } catch (error) {
    feedback.textContent = error.message;
    feedback.hidden = false;
    for (const button of form.querySelectorAll('button')) button.disabled = false;
  }
});

function draw(samples) {
  const section = document.querySelector('#usage');
  section.hidden = !samples?.length;
  if (section.hidden) return;
  const chart = document.querySelector('#usage-chart');
  const ctx = chart.getContext('2d');
  const styles = getComputedStyle(chart);
  const width = chart.width, height = chart.height;
  ctx.clearRect(0, 0, width, height);
  ctx.strokeStyle = styles.getPropertyValue('--border');
  ctx.lineWidth = 1;
  for (let i = 1; i <= 3; i++) {
    const y = i * height / 4;
    ctx.beginPath();
    ctx.moveTo(0, y);
    ctx.lineTo(width, y);
    ctx.stroke();
  }
  for (const [field, color] of [['cpu', '--accent'], ['memory', '--memory']]) {
    ctx.strokeStyle = styles.getPropertyValue(color);
    ctx.lineWidth = 3;
    ctx.beginPath();
    samples.forEach((sample, i) => {
      const x = 8 + (width - 16) * i / Math.max(1, samples.length - 1);
      const y = 8 + (height - 16) * (1 - Math.min(100, Math.max(0, sample[field])) / 100);
      if (i === 0) ctx.moveTo(x, y); else ctx.lineTo(x, y);
      if (samples.length === 1) ctx.lineTo(x + 6, y);
    });
    ctx.stroke();
  }
  const latest = samples.at(-1);
  document.querySelector('#last-usage').textContent = `Last sample · CPU ${latest.cpu.toFixed(1)}% · Memory ${latest.memory.toFixed(1)}%`;
}

function rows(selector, data, labels, empty) {
  const target = document.querySelector(selector);
  target.replaceChildren();
  for (const row of data ?? []) {
    const item = document.createElement('li');
    const aside = document.createElement('span');
    const [name, description] = labels(row);
    item.append(document.createTextNode(name), aside);
    aside.textContent = description;
    target.append(item);
  }
  if (!target.childElementCount) {
    const item = document.createElement('li');
    item.className = 'hint';
    item.textContent = empty;
    target.append(item);
  }
}

async function refresh() {
  try {
    const response = await fetch('/api/status');
    if (!response.ok) throw new Error();
    const data = await response.json();
    document.querySelector('#state').textContent = data.state;
    const worker = document.body.dataset.role === 'worker';
    document.querySelector('#connection').textContent = data.message || (data.state === 'Stopped' ? 'Service is off.' : data.connected
      ? (worker ? (data.registered ? 'Worker registered with coordinator.' : 'Connected to coordinator. Waiting for worker registration.') : 'Coordinator connected.')
      : 'Waiting for coordinator telemetry.');
    if (worker) {
      draw(data.samples);
      rows('#tasks', data.tasks, task => [
        task.source_file || task.id, [task.status, task.duration_ms ? `${task.duration_ms} ms` : ''].filter(Boolean).join(' · '),
      ], 'No tasks to display.');
    } else {
      rows('#workers', data.workers, worker => [worker.id, worker.healthy ? 'Healthy' : 'Offline'], 'No workers registered.');
    }
  } catch {
    document.querySelector('#connection').textContent = 'Control center is unavailable.';
  } finally {
    setTimeout(refresh, 3000);
  }
}
refresh();
