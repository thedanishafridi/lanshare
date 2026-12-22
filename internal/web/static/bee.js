// The logo's flight. Press the bee and it warms up, takes off, looks back at home, visits what is on the page,
// dances toward a nearby device the way bees do, and lands exactly where it started.
//
// It is a small simulation, not a path: the script below only says where the bee wants to be. Real bees fly in
// straight dashes joined by quick snap turns, lean into every change of direction, and brake in steps before landing.
'use strict';

window.createBeeFlight = ({ button, svg, calm }) => {
  const TAU = Math.PI * 2;
  const HOME = 36; // px, the logo's size at rest
  const BOX = 132; // px, the canvas around the flying bee
  const SAMPLES = 7; // wing positions averaged into one frame, which is what blurs them

  const clamp = (v, lo, hi) => Math.max(lo, Math.min(hi, v));
  const mix = (a, b, t) => a + (b - a) * t;
  const turn = (from, to) => ((((to - from + Math.PI) % TAU) + TAU) % TAU) - Math.PI; // shortest way round
  const smooth = (t) => t * t * t * (t * (t * 6 - 15) + 10);
  const rand = (lo, hi) => mix(lo, hi, Math.random());
  // Moves a value toward a goal at the same rate whatever the frame rate.
  const ease = (v, goal, rate, dt) => goal + (v - goal) * Math.exp(-rate * dt);

  // ---------- Drawing: the logo's own shapes, on its own 120-unit grid ----------

  const PAGE = new Path2D('M9.6 0C3.36 -14.1 0 -25.85 0 -44Q0 -47 3 -47H18L32 -33V-25.85C32 -14.1 26.24 -5.64 22.4 0Q16 3 9.6 0Z');
  const FOLD = new Path2D('M17.4 -49V-32.4H34');
  const LINES = new Path2D('M7 -25.85H24M9.5 -15.98H18');
  const LOWER = new Path2D('M4 0C-2 -12 -3 -27 4 -34C11 -39 20 -32 19 -21C18 -11 13 -4 9 0Z');
  const STRIPES = [
    [new Path2D('M44.14 72.37A39 39 0 0 1 75.86 72.37'), 6.6, 13.6],
    [new Path2D('M43.75 86.44A27 27 0 0 1 76.25 86.44'), 6.6, 13.6],
    [new Path2D('M50.77 96.18A15 15 0 0 1 69.23 96.18'), 6.4, 13.4],
  ];
  const FEELERS = [new Path2D('M56.5 27C55.5 19.5 51 14.5 44.5 13.5'), new Path2D('M63.5 27C64.5 19.5 69 14.5 75.5 13.5')];
  const oval = (x, y, rx, ry = rx) => {
    const p = new Path2D();
    p.ellipse(x, y, rx, ry, 0, 0, TAU);
    return p;
  };
  const TAIL = oval(60, 105.5, 4.8);
  const HEAD = oval(60, 33.5, 8.6);
  const CHEST = oval(60, 50.5, 10.5, 8.8);

  function about(c, x, y, angle, sx = 1) {
    c.translate(x, y);
    c.rotate(angle);
    c.scale(sx, 1);
    c.translate(-x, -y);
  }

  // Gaps between the parts are cut right through, so the page shows behind them.
  function cut(c, path, width) {
    c.globalCompositeOperation = 'destination-out';
    c.lineWidth = width;
    c.stroke(path);
    c.globalCompositeOperation = 'source-over';
  }

  function drawBee(c, b, sweep) {
    c.lineCap = 'round';
    c.lineJoin = 'round';
    for (const side of [1, -1]) {
      c.save();
      if (side < 0) c.transform(-1, 0, 0, 1, 120, 0);
      // Leaning turns one wing toward you and the other away.
      const width = Math.cos(b.bank * side * 0.9 + 0.32 * b.power) / Math.cos(0.32 * b.power);
      c.save();
      about(c, 66, 55, b.fold * 0.5 - sweep * 0.7, width);
      c.translate(67, 52);
      c.rotate((104 * Math.PI) / 180);
      c.fill(LOWER);
      c.restore();
      about(c, 66, 52, b.fold + sweep, width * (1 - Math.abs(sweep) * 0.22));
      c.translate(62, 43.5);
      c.rotate((50 * Math.PI) / 180);
      cut(c, PAGE, 8.8);
      c.fill(PAGE);
      c.lineWidth = 1.6;
      c.stroke(PAGE);
      c.lineCap = 'butt';
      cut(c, FOLD, 3.2);
      c.lineCap = 'round';
      cut(c, LINES, 3.84);
      c.restore();
    }

    // The tail trails behind a turn, each stripe a little more than the one before.
    c.save();
    for (const [path, width, gap] of STRIPES) {
      about(c, 60, 60, b.bend * 0.34);
      cut(c, path, gap);
      c.lineWidth = width;
      c.stroke(path);
    }
    about(c, 60, 60, b.bend * 0.2);
    c.fill(TAIL);
    c.restore();

    c.save();
    about(c, 60, 42, b.look);
    c.lineWidth = 3.6;
    FEELERS.forEach((path, i) => {
      c.save();
      about(c, 60, 28, b.feelers[i]);
      c.stroke(path);
      c.restore();
    });
    cut(c, HEAD, 5);
    c.fill(HEAD);
    c.restore();
    cut(c, CHEST, 6);
    c.fill(CHEST);
  }

  // ---------- State ----------

  let on = false;
  let layers = null;
  let spare = null;
  let bee = null;
  let plan = null;
  let last = 0;
  let calledHome = false;

  function makeLayers() {
    const make = () => {
      const node = document.createElement('canvas');
      node.className = 'bee-air';
      node.setAttribute('aria-hidden', 'true');
      document.body.append(node);
      return node;
    };
    layers = { shade: make(), body: make(), theme: null, ink: '', ratio: 0 };
    spare = spare || document.createElement('canvas');
  }

  const middle = (node) => {
    const r = node.getBoundingClientRect();
    return { x: r.left + r.width / 2, y: r.top + r.height / 2, r: Math.min(r.width, r.height) / 2 };
  };
  const homeAt = () => middle(svg);

  const shown = (node) => {
    if (!node || !node.checkVisibility()) return false;
    const r = node.getBoundingClientRect();
    return r.width > 0 && r.left >= 0 && r.top >= 0 && r.right <= innerWidth && r.bottom <= innerHeight;
  };

  // Keeps the whole bee on the screen.
  const inside = (p) => ({ x: clamp(p.x, 34, innerWidth - 34), y: clamp(p.y, 34, innerHeight - 34) });

  // ---------- Flying ----------

  // want: a point to reach, how fast, how high, and what to look at on the way.
  function fly(b, dt, now) {
    const w = b.want;
    const to = w.to();
    const dx = to.x - b.x;
    const dy = to.y - b.y;
    const far = Math.hypot(dx, dy);
    const straight = Math.atan2(dy, dx);

    // Dashes: hold a course, then snap to a new one. Far away the aim is loose, close by it is true.
    b.aim -= dt;
    if (far < 80 || w.tight) {
      b.course += turn(b.course, straight) * (1 - Math.exp(-14 * dt));
    } else if (b.aim <= 0 || Math.abs(turn(b.course, straight)) > 0.75) {
      b.veer = -Math.sign(b.veer) * rand(0.35, 1) * clamp(far / 700, 0.12, 0.5);
      b.course = straight + b.veer;
      b.aim = rand(0.26, 0.6);
    }

    let speed = Math.min(w.speed, far * w.brake);
    if (b.scare > 0) {
      b.scare -= dt;
      speed = 620;
    }
    const course = b.scare > 0 ? b.away : b.course;
    // Air is never still: a slow drift that never quite repeats.
    const drift = w.drift ?? 15;
    const gx = Math.cos(course) * speed + drift * (Math.sin(now * 3.1 + b.seed) + Math.sin(now * 5.3 + b.seed * 2) * 0.7);
    const gy = Math.sin(course) * speed + drift * (Math.sin(now * 3.7 + b.seed * 3) + Math.sin(now * 4.9) * 0.7);
    let ax = (gx - b.vx) * 7.5;
    let ay = (gy - b.vy) * 7.5;
    const pull = Math.hypot(ax, ay);
    if (pull > 2600) {
      ax *= 2600 / pull;
      ay *= 2600 / pull;
    }
    b.vx += ax * dt;
    b.vy += ay * dt;
    b.x += b.vx * dt;
    b.y += b.vy * dt;

    // Height rides on a soft spring, so it dips and recovers.
    const up = w.high + Math.sin(now * 2.3 + b.seed) * 2.2;
    b.vz += ((up - b.z) * 60 - b.vz * 11) * dt;
    b.z = Math.max(0, b.z + b.vz * dt);

    // Facing: the head goes first, the body follows in one fast turn.
    let heading = w.heading;
    if (heading === undefined && w.face) {
      const at = w.face();
      heading = Math.atan2(at.y - b.y, at.x - b.x) + Math.PI / 2;
    }
    if (heading === undefined) heading = Math.hypot(b.vx, b.vy) > 40 ? course + Math.PI / 2 : b.heading;
    const off = turn(b.heading, heading);
    const was = b.heading;
    if (!b.snap && Math.abs(off) > 0.3) b.snap = { from: was, by: off, t: 0, last: 0.12 + Math.abs(off) * 0.075 };
    if (b.snap) {
      b.snap.t += dt;
      const t = Math.min(1, b.snap.t / b.snap.last);
      b.heading = b.snap.from + b.snap.by * smooth(t);
      if (t === 1) b.snap = null;
    } else {
      b.heading += off * (1 - Math.exp(-5 * dt));
    }
    const spin = turn(was, b.heading) / dt;
    b.look = ease(b.look, clamp(turn(b.heading, heading), -0.5, 0.5), 26, dt);
    b.bend = ease(b.bend, clamp(-spin * 0.035, -0.42, 0.42), 13, dt);

    // Leaning, from the push it takes to make the move.
    const side = ax * Math.cos(b.heading) + ay * Math.sin(b.heading);
    const ahead = ax * Math.sin(b.heading) - ay * Math.cos(b.heading);
    b.bank = ease(b.bank, clamp(side / 2300, -0.85, 0.85), 16, dt);
    b.pitch = ease(b.pitch, clamp(ahead / 2600, -0.5, 0.5), 12, dt);
  }

  function render(b) {
    const L = layers;
    const ratio = Math.min(3, devicePixelRatio || 1);
    const px = Math.round(BOX * ratio);
    if (L.ratio !== ratio) {
      L.ratio = ratio;
      for (const node of [L.body, L.shade, spare]) node.width = node.height = px;
    }
    const theme = document.documentElement.dataset.theme;
    if (L.theme !== theme) {
      L.theme = theme;
      L.ink = getComputedStyle(svg).getPropertyValue('--ink').trim();
    }

    // Higher is nearer to you, so it grows a little.
    const unit = (HOME / 120) * ratio * (1 + b.z * 0.0105) * b.squash;
    const c = L.body.getContext('2d');
    const s = spare.getContext('2d');
    c.clearRect(0, 0, px, px);
    const samples = b.power > 0.02 ? SAMPLES : 1;
    c.globalCompositeOperation = 'lighter';
    c.globalAlpha = 1 / samples;
    for (let i = 0; i < samples; i++) {
      s.setTransform(1, 0, 0, 1, 0, 0);
      s.clearRect(0, 0, px, px);
      s.translate(px / 2, px / 2);
      s.rotate(b.heading);
      s.scale(unit * Math.cos(b.bank * 0.75), unit * Math.cos(b.pitch * 0.8));
      s.translate(-60, -60);
      s.fillStyle = s.strokeStyle = L.ink;
      drawBee(s, b, b.power * (0.1 + 0.42 * Math.sin(b.stroke - (i / samples) * b.shutter)));
      c.drawImage(spare, 0, 0);
    }
    c.globalCompositeOperation = 'source-over';
    c.globalAlpha = 1;
    L.body.style.transform = `translate3d(${b.x - BOX / 2}px,${b.y - BOX / 2 - b.z * 0.25}px,0)`;

    // The shadow is the same bee on the page below. It slides away, softens and fades as the bee climbs.
    s.setTransform(1, 0, 0, 1, 0, 0);
    s.globalCompositeOperation = 'copy';
    s.drawImage(L.body, 0, 0);
    s.globalCompositeOperation = 'source-in';
    s.fillStyle = '#000';
    s.fillRect(0, 0, px, px);
    s.globalCompositeOperation = 'source-over';
    const g = L.shade.getContext('2d');
    g.clearRect(0, 0, px, px);
    const dark = theme === 'dark';
    if (dark) {
      // Black on near-black shows nothing, so the bee brings a little moonlight for its shadow to fall in.
      const glow = 0.15 * clamp(b.z / 14, 0, 1);
      const pool = g.createRadialGradient(px / 2, px / 2, 0, px / 2, px / 2, px / 2);
      for (let i = 0; i <= 8; i++) pool.addColorStop(i / 8, `rgba(206,214,244,${glow * (Math.cos((i / 8) * Math.PI) * 0.5 + 0.5)})`);
      g.fillStyle = pool;
      g.fillRect(0, 0, px, px);
    }
    const small = px / (1 + b.z * 0.004);
    g.globalAlpha = (dark ? 1 : 0.36) * clamp(b.z / 5, 0, 1) * (1 - clamp(b.z / 150, 0, 0.5));
    g.drawImage(spare, (px - small) / 2, (px - small) / 2, small, small);
    g.globalAlpha = 1;
    L.shade.style.filter = `blur(${(0.6 + b.z * 0.05).toFixed(2)}px)`;
    L.shade.style.transform = `translate3d(${b.x - BOX / 2 + b.z * 0.42}px,${b.y - BOX / 2 + b.z * 0.95}px,0)`;
  }

  // ---------- What it does, in order. Each yield waits for the next frame. ----------

  const gap = (p) => Math.hypot(p.x - bee.x, p.y - bee.y);

  function* until(test, limit) {
    for (let t = 0; t < limit && !test(); t += bee.dt) yield;
  }
  const wait = (seconds) => until(() => false, seconds);

  function* tween(seconds, step) {
    for (let t = 0; t < seconds; t += bee.dt) {
      step(smooth(t / seconds));
      yield;
    }
    step(1);
  }

  // Goes to a spot beside something, stops, and looks it over while swaying from side to side.
  function* inspect(node) {
    const at = middle(node);
    const from = Math.atan2(bee.y - at.y, bee.x - at.x) + rand(-0.5, 0.5);
    const reach = Math.min(at.r, 44) + 34;
    const spot = (angle) => inside({ x: at.x + Math.cos(angle) * reach, y: at.y + Math.sin(angle) * reach });
    bee.want = { to: () => spot(from), speed: rand(540, 660), brake: 3.8, high: 34 };
    yield* until(() => gap(spot(from)) < 26, 4);
    const way = Math.random() < 0.5 ? -1 : 1;
    let t = 0;
    bee.want = {
      to: () => spot(from + way * Math.sin(t * 4.4) * 0.42), face: () => at, speed: 150, brake: 7, high: 21, tight: true, drift: 9,
    };
    for (const stay = rand(0.7, 1); t < stay; t += bee.dt) yield;
  }

  // Brakes in steps, hovers a moment to line up, then lowers itself.
  function* approach(at, heading, side) {
    const near = () => ({ x: at().x + side.x, y: at().y + side.y });
    bee.want = { to: near, speed: 600, brake: 2.8, high: 32 };
    yield* until(() => gap(near()) < 90, 5);
    bee.want = { to: near, speed: 170, brake: 3.6, high: 24, tight: true, drift: 10, face: at };
    yield* until(() => gap(near()) < 12, 2);
    bee.want = { to: near, speed: 170, brake: 6, high: 17, tight: true, drift: 10, heading };
    yield* wait(0.32);
  }

  function* touchDown(at, heading, high = 0) {
    const from = { ...bee };
    const by = turn(from.heading, heading);
    bee.held = true;
    yield* tween(0.36, (t) => {
      const end = at();
      bee.x = mix(from.x, end.x, t);
      bee.y = mix(from.y, end.y, t);
      bee.z = mix(from.z, high, t * t);
      bee.heading = from.heading + by * t;
      bee.look = mix(from.look, 0, t);
      bee.bend = mix(from.bend, 0, t);
      bee.bank = mix(from.bank, 0, t);
      bee.pitch = mix(from.pitch, 0, t) - 0.22 * Math.sin(t * Math.PI);
    });
    bee.vx = bee.vy = bee.vz = 0;
    bee.snap = null;
  }

  // The weight arrives after the feet do.
  function* settle() {
    yield* tween(0.3, (t) => {
      bee.squash = 1 - Math.sin(t * Math.PI) * 0.07;
      bee.buzz = 1 - t;
    });
  }

  // Bees shiver their flight muscles warm before they go.
  function* liftOff() {
    bee.held = true;
    yield* tween(0.46, (t) => {
      bee.buzz = t * t;
      bee.squash = 1 - 0.06 * t;
      bee.feelers = [Math.sin(t * 19) * 0.16 * (1 - t), Math.sin(t * 17 + 1) * 0.16 * (1 - t)];
      bee.bend = Math.sin(t * 70) * 0.05;
    });
    bee.squash = 1;
    bee.held = false;
    bee.vz = 210;
  }

  // On your own device it dances. Straight runs with a waggle point at the nearest device, and between
  // them it circles back, one side then the other: how a bee tells the others where something is.
  function* dance(me, target) {
    const at = middle(me);
    const line = target ? Math.atan2(target.y - at.y, target.x - at.x) : -Math.PI / 2;
    const ux = Math.cos(line);
    const uy = Math.sin(line);
    const facing = line + Math.PI / 2;
    const long = Math.min(at.r * 0.85, 26);
    const from = { x: at.x - ux * long * 0.5, y: at.y - uy * long * 0.5 };
    const place = (along, across) => {
      bee.x = from.x + ux * along - uy * across;
      bee.y = from.y + uy * along + ux * across;
    };
    yield* approach(() => from, facing, { x: -ux * 26, y: -uy * 26 });
    yield* touchDown(() => from, facing, 3);
    yield* settle();
    if (!target) {
      // Nobody to point at: it looks one way, then the other.
      for (const [a, b] of [[0, -0.55], [-0.55, 0.55], [0.55, 0]]) {
        yield* tween(0.2, (t) => (bee.look = mix(a, b, t)));
        yield* wait(rand(0.25, 0.45));
      }
      return;
    }
    yield* wait(0.16);
    for (const way of [1, -1]) {
      let clock = 0;
      bee.buzz = 0.16;
      yield* tween(0.64, (t) => {
        clock += bee.dt;
        const shake = Math.sin(clock * TAU * 12.5) * Math.sin(t * Math.PI) ** 0.5;
        place(long * t, shake * 1.5);
        bee.heading = facing + shake * 0.13;
        bee.bend = -shake * 0.5;
      });
      bee.buzz = 0;
      yield* tween(0.5, (t) => {
        const a = t * Math.PI;
        place(long * (0.5 + Math.cos(a) * 0.5), Math.sin(a) * long * 0.52 * way);
        bee.heading = facing + way * t * TAU;
        bee.bend = -way * Math.sin(a) * 0.3;
      });
      bee.heading = facing;
    }
    yield* wait(0.2);
  }

  function* goHome() {
    yield* approach(homeAt, 0, { x: 5, y: 30 });
    yield* touchDown(homeAt, 0);
    yield* settle();
    // Two slow beats, wings coming to rest.
    yield* tween(0.42, (t) => {
      bee.fold = Math.sin(t * TAU * 1.5) * 0.16 * (1 - t);
      bee.feelers = [-Math.sin(t * Math.PI) * 0.2, Math.sin(t * Math.PI) * 0.2];
    });
  }

  function* trip() {
    yield* liftOff();
    // Leaving, a bee turns round and backs away in widening arcs, learning what home looks like.
    const home = homeAt();
    const lean = innerWidth < 600 ? 0.75 : 1;
    let t = 0;
    bee.want = {
      to: () => {
        const r = (46 + t * 82) * lean;
        const a = 0.82 + Math.sin(t * 5.2) * 0.6;
        return inside({ x: home.x + Math.cos(a) * r, y: home.y + Math.sin(a) * r });
      },
      face: () => home, speed: 330, brake: 7, high: 26, tight: true, drift: 6,
    };
    for (; t < 1.3; t += bee.dt) yield;

    const pick = (list) => list.splice(Math.floor(Math.random() * list.length), 1)[0];
    const things = ['#theme-body', '#history-btn', '#ghost-btn', '#dropzone', '#add-link', '#pill']
      .map((id) => document.querySelector(id)).filter(shown);
    const friend = pick([...document.querySelectorAll('#peers .tile')].filter(shown));
    if (things.length) yield* inspect(pick(things));
    if (friend) yield* inspect(friend);
    else if (things.length) yield* inspect(pick(things));

    const me = document.querySelector('#me-tile');
    if (shown(me)) {
      yield* dance(me, friend && middle(friend));
      yield* liftOff();
      // One loop for the fun of it, then home.
      const { x, y } = bee;
      let a = 0;
      bee.want = {
        to: () => inside({ x: x - Math.sin(a) * 92, y: y - 62 + Math.cos(a) * 62 }), speed: 520, brake: 11, high: 40, tight: true,
      };
      for (; a < TAU * 0.92; a += bee.dt * 7.4) yield;
    }
    yield* goHome();
  }

  // ---------- Running ----------

  function frame(ms) {
    if (!on) return;
    const now = ms / 1000;
    // A hidden tab stops the clock; the bee carries on from where it was.
    const dt = last ? clamp(now - last, 0, 1 / 30) : 1 / 60;
    last = now;
    if (dt > 0) {
      bee.dt = dt;
      if (plan.next().done) {
        stop();
        return;
      }
      if (!bee.held) {
        fly(bee, dt, now);
        bee.buzz = 1;
        const flick = Math.sin(now * 6.1 + bee.seed) * Math.sin(now * 2.7) * 0.09;
        bee.feelers = [flick - bee.pitch * 0.2, flick + bee.pitch * 0.2];
      }
      bee.power = ease(bee.power, bee.buzz, 22, dt);
      // Slower than a real wing, so the screen shows a living blur and not a frozen fan.
      bee.shutter = TAU * 31 * dt;
      bee.stroke = (bee.stroke + bee.shutter) % TAU;
      render(bee);
    }
    requestAnimationFrame(frame);
  }

  function start() {
    makeLayers();
    const { x, y } = homeAt();
    bee = {
      x, y, z: 0, vx: 0, vy: 0, vz: 0, dt: 1 / 60, seed: rand(0, 100), want: null, held: true,
      heading: 0, snap: null, course: 0.8, veer: 1, aim: 0, scare: 0, away: 0,
      look: 0, bend: 0, bank: 0, pitch: 0, feelers: [0, 0], fold: 0, squash: 1,
      buzz: 0, power: 0, stroke: 0, shutter: 0,
    };
    calledHome = false;
    plan = trip();
    on = true;
    last = 0;
    render(bee);
    svg.style.visibility = 'hidden';
    addEventListener('pointermove', shy, { passive: true });
    addEventListener('resize', recall);
    requestAnimationFrame(frame);
  }

  function stop() {
    on = false;
    svg.style.visibility = '';
    layers.shade.remove();
    layers.body.remove();
    layers = bee = plan = null;
    removeEventListener('pointermove', shy);
    removeEventListener('resize', recall);
  }

  // Called back early: it drops what it is doing and heads straight home.
  function recall() {
    if (!on || calledHome) return;
    calledHome = true;
    plan = (function* () {
      bee.squash = 1;
      if (bee.held) yield* liftOff();
      yield* goHome();
    })();
  }

  // A hand that comes too close makes it dart aside.
  function shy(e) {
    if (e.pointerType === 'touch' || bee.held || bee.scare > 0 || calledHome) return;
    const dx = bee.x - e.clientX;
    const dy = bee.y - e.clientY;
    if (Math.hypot(dx, dy) > 46) return;
    bee.away = Math.atan2(dy, dx) + rand(-0.6, 0.6);
    // Never out of the window.
    const x = bee.x + Math.cos(bee.away) * 120;
    const y = bee.y + Math.sin(bee.away) * 120;
    if (x < 30 || x > innerWidth - 30) bee.away = Math.PI - bee.away;
    if (y < 30 || y > innerHeight - 30) bee.away = -bee.away;
    bee.scare = 0.2;
    bee.vz += 90;
  }

  button.addEventListener('click', () => {
    if (on) recall();
    else if (!calm.matches) start();
    else svg.animate({ opacity: [1, 0.4, 1] }, { duration: 500, easing: 'ease-in-out' }); // it heard you, and stays put
  });
  calm.addEventListener('change', () => calm.matches && on && stop());
  return { recall };
};
