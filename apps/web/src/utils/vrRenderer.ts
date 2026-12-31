import { VRTextureLimitError, type ProjectionScope, type VRViewAngles } from './vrProjection';

// A single full-screen triangle. Each pixel traces one ray onto the video sphere.
// Translation assumes constant depth. Neither eye contains a per-pixel depth map.
const vertex = `#version 300 es
uniform vec2 extent;
uniform vec3 angles;
out vec3 direction;
mat2 rotate(float a) {
  return mat2(cos(a), sin(a), -sin(a), cos(a));
}
void main() {
  vec2 screen = vec2(gl_VertexID == 1 ? 3. : -1., gl_VertexID == 2 ? 3. : -1.);
  gl_Position = vec4(screen, 0., 1.);
  // Rotation is linear. Interpolate the unnormalized direction across
  // the triangle instead of rotating every pixel of a high-DPI canvas.
  direction = vec3(rotate(angles.z) * (screen * extent), 1.);
  direction.zy = rotate(angles.y) * direction.zy;
  direction.zx = rotate(-angles.x) * direction.zx;
}`;

const fragment = `#version 300 es
precision highp float;
in vec3 direction;
out vec4 color;
uniform sampler2D frame;
uniform vec3 origin;
uniform bool panorama;
const float PI = 3.14159265359;
void main() {
  vec3 hit = normalize(direction);
  if (any(notEqual(origin, vec3(0.)))) {
    float b = dot(origin, hit);
    hit = origin + hit * (sqrt(1. - dot(origin, origin) + b*b) - b);
  }
  // Preserve the original sphere's forward meridian at 1/4 of the full frame.
  float u = .25 + atan(hit.x, hit.z) / (2. * PI);
  float edge = .5 / float(textureSize(frame, 0).x);
  if (!panorama) u = clamp(u, edge, .5 - edge);
  float v = .5 - asin(clamp(hit.y, -1., 1.)) / PI;
  color = texture(frame, vec2(u, v));
}`;

export interface VRPose extends VRViewAngles {
  roll: number;
  x: number;
  y: number;
  z: number;
}

export function createVRRenderer(
  canvas: HTMLCanvasElement,
  video: HTMLVideoElement,
  scope: ProjectionScope
) {
  const gl = canvas.getContext('webgl2', { alpha: false, antialias: false, depth: false });
  if (!gl) throw new Error('WebGL 2 unavailable');
  const limit = gl.getParameter(gl.MAX_TEXTURE_SIZE);
  const checkSize = () => {
    if (video.videoWidth > limit || video.videoHeight > limit)
      throw new VRTextureLimitError(`Video exceeds the ${limit}px texture limit`);
  };
  checkSize();
  const program = gl.createProgram();
  if (!program) throw new Error('Cannot create VR program');
  const texture = gl.createTexture();
  const dispose = () => {
    gl.useProgram(null);
    gl.deleteTexture(texture);
    gl.deleteProgram(program);
  };
  try {
    if (!texture) throw new Error('Cannot create VR texture');
    for (const [type, source] of [
      [gl.VERTEX_SHADER, vertex],
      [gl.FRAGMENT_SHADER, fragment],
    ] as const) {
      const shader = gl.createShader(type);
      if (!shader) throw new Error('Cannot create VR shader');
      gl.shaderSource(shader, source);
      gl.compileShader(shader);
      gl.attachShader(program, shader);
      gl.deleteShader(shader);
    }
    gl.linkProgram(program);
    if (!gl.getProgramParameter(program, gl.LINK_STATUS))
      throw new Error(gl.getProgramInfoLog(program) || 'Cannot link VR shaders');
    gl.useProgram(program);
    gl.bindTexture(gl.TEXTURE_2D, texture);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR);
    gl.texParameteri(
      gl.TEXTURE_2D,
      gl.TEXTURE_WRAP_S,
      scope.wrapsYaw ? gl.REPEAT : gl.CLAMP_TO_EDGE
    );
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE);
    gl.uniform1i(gl.getUniformLocation(program, 'panorama'), Number(scope.wrapsYaw));
  } catch (error) {
    dispose();
    throw error;
  }
  const angles = gl.getUniformLocation(program, 'angles');
  const origin = gl.getUniformLocation(program, 'origin');
  const extent = gl.getUniformLocation(program, 'extent');
  let textureWidth = 0;
  let textureHeight = 0;
  let viewportWidth = 0;
  let viewportHeight = 0;
  let cssWidth = 1;
  let cssHeight = 1;
  let renderScale = 1;

  // A stereo frame contributes only one eye to the projection. Supersampling
  // beyond its detail costs a full ray trace per extra pixel on every frame.
  // Keep CSS resolution as the baseline until the frame budget asks for less.
  const resizeViewport = () => {
    const density = Math.min(window.devicePixelRatio || 1, 2);
    const source = Math.min(
      (video.videoWidth * scope.repeatX) / cssWidth,
      video.videoHeight / cssHeight
    );
    const base = Math.min(density, Math.max(1, source));
    const scale = Math.min(base, Math.max(0.75, base * renderScale));
    const w = Math.max(1, Math.round(cssWidth * scale));
    const h = Math.max(1, Math.round(cssHeight * scale));
    if (w === viewportWidth && h === viewportHeight) return false;
    canvas.width = viewportWidth = w;
    canvas.height = viewportHeight = h;
    gl.viewport(0, 0, w, h);
    return true;
  };
  return {
    dispose,
    resize(width: number, height: number, scale = 1) {
      cssWidth = width;
      cssHeight = height;
      renderScale = scale;
      return resizeViewport();
    },
    setView(pose: VRPose, fov: number, aspect: number) {
      const rad = Math.PI / 180;
      const h = Math.tan((fov * rad) / 2);
      gl.uniform2f(extent, h * aspect, h);
      gl.uniform3f(angles, pose.yaw * rad, pose.pitch * rad, pose.roll * rad);
      gl.uniform3f(origin, pose.x, pose.y, pose.z);
    },
    draw(newFrame: boolean) {
      if (video.readyState < 2 || !video.videoWidth || !video.videoHeight) return;
      if (textureWidth !== video.videoWidth || textureHeight !== video.videoHeight) {
        // This also handles an adaptive stream changing resolution in place.
        checkSize();
        resizeViewport();
        gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, video);
        if (gl.getError() !== gl.NO_ERROR)
          throw new VRTextureLimitError('The VR viewer could not upload the video frame.');
        textureWidth = video.videoWidth;
        textureHeight = video.videoHeight;
      } else if (newFrame) {
        gl.texSubImage2D(gl.TEXTURE_2D, 0, 0, 0, gl.RGBA, gl.UNSIGNED_BYTE, video);
      }
      gl.drawArrays(gl.TRIANGLES, 0, 3);
    },
  };
}
