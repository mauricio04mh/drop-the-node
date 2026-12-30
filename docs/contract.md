# Contrato de comportamiento

Este documento fija qué puede hacer quien usa drop-the-node y qué le promete el sistema en cada caso, también cuando hay almacenes caídos o lentos. La sección 7 describe además la interfaz interna entre el cliente y cada almacén. Describe solo lo que se ve desde fuera: no menciona Ray, actores, procesos ni la forma de replicar. Por eso vale igual para el prototipo y para la versión nativa, y cualquier cambio interno debe seguir cumpliéndolo.

Cada promesa sale de una decisión de [`decisions.md`](decisions.md), que explica el porqué. El contrato no toma decisiones propias: si una promesa necesita una decisión, esta está en `decisions.md`.

Al cerrar la Fase 1 este contrato se congela, salvo la sección 7: solo se cambia con una justificación escrita.

Cambios justificados desde entonces: se añaden los permisos y el error `Forbidden` (§ 2.1, § 2.7), y las promesas pasan a valer también ante caídas de nodos enteros y particiones de red (§ 4, § 5). Los dos amplían lo que el sistema promete sin cambiar ni retirar nada de lo prometido. Los permisos responden a que retirar es definitivo y a que los almacenes se piden copias entre sí: sin identidad, cualquiera que alcanzara la red podría retirar pistas o hacerse pasar por un almacén (ver «Quién puede hacer qué»). El prototipo no implementa ninguno de los dos cambios: no tiene autenticación y todos sus almacenes están en una sola máquina.

También se añade un segundo alcance de retirada, la de una sola pista (§ 3.4). Lo que ya hacía `withdraw` no cambia y sigue siendo el valor por defecto. Responde a que, sin editar y retirando siempre la grabación, unos metadatos mal escritos no se podían quitar sin prohibir el audio. El prototipo solo retira grabaciones.

Se precisa además qué errores llevan identificador de operación (§ 2.1): los que se producen antes de empezar la operación no lo tienen. No cambia nada de lo prometido. Las dos implementaciones ya lo hacían así, y las pruebas de contrato comunes (`tests/contract/`) mostraron que el texto anterior decía otra cosa.

Notación: **S** almacenes, **N** réplicas de cada objeto, **F** almacenes caídos a la vez. Valores actuales: S = 5, N = 3, F = 2 (ver «Cuántas copias guardar de cada objeto y en cuántos almacenes»).

---

## 1. Conceptos visibles

### Pista

Una pista es audio con sus metadatos, subido una vez y nunca editado. Para corregir unos metadatos se sube de nuevo, lo que produce otra pista, y se retira la anterior sola (§ 3.4).

### Identificador de pista

- Es el SHA-256 de su manifiesto, escrito como 64 caracteres hexadecimales en minúsculas.
- Lo calcula el sistema al subir y lo devuelve `upload`. Quien usa el sistema no lo elige.
- Dos subidas con el mismo audio y los mismos metadatos producen el mismo identificador (ver § 2.4).
- Un identificador que no tenga esa forma se rechaza con `Invalid` antes de consultar ningún almacén.

### Metadatos

| Campo | Lo da | Reglas |
|---|---|---|
| `title` | quien sube | Texto no vacío, de como mucho 200 caracteres, en NFC y sin espacios en los extremos (ver «Cuánto puede durar una operación» y «Cómo se normalizan los textos de una pista»). |
| `artist` | quien sube | Las mismas reglas que `title`. |
| `license` | quien sube | Obligatoria, de una lista cerrada: `CC0-1.0`, `CC-BY-4.0`, `CC-BY-SA-4.0`, `CC-BY-NC-4.0`, `public-domain`. |
| `duration` | el sistema | Segundos, calculada a partir de los segmentos. Si quien sube la envía, se rechaza con `Invalid`. |

### Estados de una pista

```text
no existe ──upload──▶ subiendo (invisible) ──▶ visible ──▶ confirmada
                                                  │            │
                                                  └─withdraw───┴──▶ retirada
```

- **Subiendo:** sus segmentos ya pueden estar guardados, pero ningún almacén tiene todavía su manifiesto: ninguna búsqueda la devuelve y no se puede reproducir.
- **Visible:** algún almacén tiene su manifiesto. Puede aparecer en las búsquedas y se reproduce entera, porque todos sus segmentos se guardaron antes. Una pista pasa por este estado mientras se escribe su manifiesto, y se queda en él si la subida falla a mitad, hasta que se repite la subida o la reparación completa las réplicas del manifiesto.
- **Confirmada:** su manifiesto tiene N réplicas. Es lo que espera `upload` para devolver el identificador, y desde ese momento se cumplen todas las garantías de la búsqueda (§ 3.2).
- **Retirada:** es definitivo y tiene dos alcances. Retirar la **grabación**, que es lo normal, retira también cualquier otra pista con el mismo archivo original, ya subida o que se suba después. Retirar **solo la pista** no afecta a las demás. En los dos casos la pista retirada no vuelve a estar visible, ni siquiera subiéndola de nuevo (§ 3.1, § 3.4).

Los cambios de estado solo avanzan en el sentido de las flechas. Ninguna operación devuelve una pista a un estado anterior.

---

## 2. Convenciones comunes

### 2.1 Errores

Se usan las clases de error del principio P5 de [`principles.md`](principles.md). Esto es lo que significa cada una para quien usa el sistema:

| Error | Significado en este contrato | Qué debe hacer quien lo recibe |
|---|---|---|
| `Invalid` | La petición está mal formada: identificador con otra forma, metadatos que no cumplen sus reglas, archivo que no es audio válido. | Corregir la petición. Repetirla igual fallará igual. |
| `NotFound` | La pista no existe o está retirada, y el sistema puede afirmarlo con los almacenes que respondieron. | No reintentar: la respuesta es definitiva. |
| `Unavailable` | No respondieron suficientes almacenes para completar la operación o para dar una respuesta segura. En las escrituras, el resultado es **incierto** (§ 2.2). | Reintentar más tarde. Reintentar es seguro en todas las operaciones (§ 2.4). |
| `Conflict` | La petición contradice el estado actual. Solo lo usa `upload` (§ 3.1). | Revisar el estado: no tiene sentido reintentar igual. |
| `Forbidden` | El papel de quien pide no permite la operación (§ 2.7). Ningún almacén aplicó nada. | No reintentar con la misma identidad. |

`Corrupt` nunca llega a quien usa el sistema: cuando una réplica está dañada, el cliente la descarta y usa otra. Si no queda ninguna réplica válida, la operación termina con `Unavailable`.

Todo error lleva un mensaje legible. Si la operación llegó a empezar, lleva también su identificador (§ 2.5). Un error que se produce antes de que empiece, porque la orden no puede o no debe intentarla, lo da como nulo: un error de configuración, que no haya almacenes en marcha o un papel que no permite la operación. Por eso un `Unavailable` sin identificador nunca deja un resultado incierto (§ 2.2): no se intentó nada.

### 2.2 Resultado incierto

En `upload` y `withdraw`, un `Unavailable` **no** significa «no ocurrió». Puede que la operación se haya aplicado en parte o del todo y no se haya podido confirmar (ver «Cuándo se considera completa una subida»). Quien la recibe:

- no debe suponer que la pista no existe o que no se retiró;
- puede repetir **exactamente la misma petición** sin riesgo: no crea duplicados y completa lo que falte.

### 2.3 Plazos

- Toda operación tiene un plazo máximo. Si se agota, termina con `Unavailable`, y en las escrituras su resultado es incierto.
- Los plazos internos de cada petición a un almacén son adaptativos (ver «Cómo se detecta que un almacén falla»). Quien usa el sistema solo ve el plazo total.
- El plazo total de cada operación es configuración: `DTN_UPLOAD_TIMEOUT_SECONDS`, `DTN_SEARCH_TIMEOUT_MS` y `DTN_WITHDRAW_TIMEOUT_SECONDS` (ver «Cuánto puede durar una operación»). La reproducción tiene el suyo: `DTN_GIVE_UP_SECONDS`.

### 2.4 Repetición segura

| Operación | ¿Repetirla es seguro? | Por qué |
|---|---|---|
| `upload` | Sí | Todo se identifica por el hash de su contenido: repetir con el mismo archivo y los mismos metadatos da el mismo identificador y no crea nada nuevo. |
| `search`, `list` | Sí | Solo leen. |
| `play` | Sí | Solo lee. |
| `withdraw` | Sí | Si lo que pide ya está retirado, no escribe nada y responde éxito. |

**Supuesto:** todos los clientes usan la misma versión de `ffmpeg`, porque con ella recodificar el mismo archivo produce exactamente los mismos bytes. Las dos implementaciones escriben el mismo manifiesto con los mismos bytes, así que la misma subida da el mismo identificador en cualquiera de las dos (ver «Cómo se escriben los manifiestos y las lápidas» y «Cómo se garantiza que repetir una subida produzca lo mismo»).

### 2.5 Identificador de operación

Cada llamada recibe un identificador de operación generado por el cliente. Aparece en todos los registros de todos los procesos que participan, y en el error si lo hay (principio P7). Sirve para reconstruir el recorrido de una operación, no para la idempotencia: esta se basa en el contenido (§ 2.4).

### 2.6 Concurrencia

Varios clientes pueden usar el sistema a la vez, y un mismo cliente puede lanzar varias operaciones a la vez.

- Una búsqueda que se ejecuta mientras otra persona sube una pista puede devolverla o no. Una búsqueda que **empieza** después de que `upload` confirmó la devuelve, siempre que se cumplan las condiciones de § 3.2.
- Dos subidas simultáneas de lo mismo terminan en una sola pista, con el mismo identificador para ambas.
- Una retirada simultánea con una reproducción no la interrumpe (§ 3.4).

### 2.7 Permisos

Cada cliente se identifica con un certificado que lleva su papel (ver «Quién puede hacer qué»):

| Papel | Operaciones |
|---|---|
| `listener` | `search`, `list`, `play` |
| `uploader` | Las de `listener` y `upload` |
| `curator` | Las de `listener` y `withdraw` |
| `admin` | Las de `listener` y las estadísticas de los almacenes |

Una operación que el papel no permite termina con `Forbidden` sin ningún efecto. Una conexión sin certificado válido no llega a ningún almacén: la orden termina como un error de configuración (§ 6).

---

## 3. Operaciones

### 3.1 `upload(file, metadata) → track_id`

Sube una pista y devuelve su identificador cuando ya está confirmada.

**Entrada**

- `file`: archivo de audio en cualquier formato que el sistema sepa recodificar, de como mucho `DTN_MAX_UPLOAD_SECONDS` de audio (20 minutos) y `DTN_MAX_UPLOAD_BYTES` (200 MB) (ver «Cuánto puede durar una operación»).
- `metadata`: `title`, `artist` y `license`, con las reglas de § 1.

**Qué ocurre**

1. Se validan los metadatos y se comprueba que el archivo es audio decodificable. Si algo falla: `Invalid`, y no se escribe nada.
2. El audio se recodifica y se divide en segmentos (ver «Cómo se divide el audio en fragmentos»).
3. Se construye el manifiesto y, con él, el identificador. Antes de escribir nada, se buscan lápidas de ese identificador o del mismo archivo original (ver «Qué pasa al volver a subir una pista retirada»). Si hay alguna: `Conflict`. Si no se puede afirmar que no la haya: `Unavailable`. En ambos casos no se escribe nada.
4. Se guardan los segmentos, el segmento inicial y el original, cada uno con N réplicas.
5. Por último se guarda el manifiesto con N réplicas. La pista es visible desde que el primer almacén guarda el manifiesto. **Cuando lo tienen N, queda confirmada y `upload` devuelve su identificador.**

**Resultados**

| Resultado | Cuándo | Estado de la pista |
|---|---|---|
| `track_id` | El manifiesto tiene sus N réplicas. | Confirmada. |
| `Invalid` | Metadatos o archivo no válidos. | No existe. |
| `Conflict` | Hay una lápida para el identificador resultante o para el mismo archivo original. | Retirada. No se escribió nada. |
| `Unavailable` | Quedan menos de N almacenes vivos, o se agotó el plazo. | **Incierta:** puede no existir, o ser ya visible o confirmada. |

**Garantías**

| Tipo | Declaración |
|---|---|
| Corrección | Si `upload` devuelve un identificador, la pista está confirmada y todos sus objetos tienen N réplicas. |
| Corrección | Toda pista visible tiene todos sus segmentos guardados con N réplicas, porque se escriben antes que el manifiesto. Una subida interrumpida nunca deja una pista visible a medias. |
| Límite | Una pista puede ser visible antes de que `upload` responda, mientras se escribe el manifiesto, y también tras un `Unavailable`. Evitarlo exigiría un punto único que decida qué es visible (ver «Cuándo se considera completa una subida»). |
| Límite | Con más de S − N almacenes caídos (más de 2), `upload` termina con `Unavailable`. |
| Semántica | Tras un `Unavailable`, repetir la misma subida es seguro y la completa (§ 2.2, § 2.4). |

### 3.2 `search(query) → SearchResult` y `list() → SearchResult`

Devuelven las pistas visibles cuyos metadatos coinciden con la consulta. `list()` equivale a `search` con la consulta vacía.

**Consulta** (ver «Cómo se busca una pista»)

- Es texto libre. Una pista coincide si **cada palabra** de la consulta aparece dentro de `title` o de `artist`.
- No distingue mayúsculas de minúsculas ni letras con tilde de letras sin tilde.
- La consulta vacía coincide con todas las pistas.
- Si tiene más de 200 caracteres, se rechaza con `Invalid`.

**Resultado**

| Campo | Contenido |
|---|---|
| `tracks` | Lista de `{track_id, title, artist, duration, license}`, sin repetidos y sin pistas retiradas, ordenada por `artist`, luego `title`, luego `track_id`, para que el resultado sea reproducible. |
| `complete` | `true` si no respondieron **menos de N** almacenes. |
| `unreachable` | Nombres lógicos de los almacenes que no respondieron dentro del plazo. |

**Qué significa `complete`.** Toda pista confirmada tiene su manifiesto en N almacenes, y toda retirada confirmada tiene su lápida en N almacenes o más. Si los que no respondieron son menos de N, al menos una copia de cada uno de esos manifiestos y lápidas estaba entre los que sí respondieron. Por eso el cliente puede afirmar que el resultado está completo sin preguntar nada más (ver «Qué interfaz se ofrece»).

**Comportamiento con almacenes inaccesibles.** `search` **nunca** termina con error por falta de almacenes. Siempre devuelve lo que encontró dentro del plazo y declara si está completo. Si no responde ningún almacén, devuelve una lista vacía con `complete = false`. Así se cumple el requisito del P10 de definir cómo se comportan los metadatos cuando hay fuentes inaccesibles.

**Garantías**

| Tipo | Declaración |
|---|---|
| Corrección | Si `complete = true`, el resultado contiene todas las pistas cuya subida se confirmó antes de que empezara la búsqueda, que coinciden con la consulta y cuya retirada no se confirmó. |
| Corrección | Si `complete = true`, no contiene ninguna pista cuya retirada se confirmó antes de que empezara la búsqueda. |
| Corrección | Toda pista devuelta, completa o no, tiene todos sus segmentos guardados: se confirmaron antes que su manifiesto. |
| Límite | Si `complete = false`, puede faltar alguna pista confirmada y puede aparecer alguna retirada. El resultado lo indica, y quien lo usa decide si le basta. |
| Límite | Una pista visible que aún no está confirmada puede aparecer o faltar, también con `complete = true`. |
| Supuesto | Cada manifiesto y cada lápida tienen sus N réplicas: las réplicas perdidas se reponen antes de que un objeto acumule N pérdidas (ver «Cómo se recupera la redundancia perdida»). |

### 3.3 `play(track_id, options) → PlaybackSession`

Reproduce una pista desde los almacenes y mantiene la reproducción aunque caiga una fuente mientras quede otra válida.

**Opciones**

| Opción | Efecto |
|---|---|
| `headless` | Mismo reloj y misma medición, pero sin sonido. Es para los experimentos automáticos (ver «Cómo se reproduce una pista»). |

**Inicio.** Antes de sonar, el cliente obtiene el manifiesto, comprueba que su hash coincide con `track_id` y busca lápidas de la pista o de su archivo original. Si algún almacén que respondió tiene una, la pista está retirada. Si ninguno la tiene pero no respondieron N almacenes o más, no se puede afirmar que no esté retirada: la reproducción empieza igualmente y `started` lo indica (ver «Cómo encuentra el cliente la lápida de una pista»). Errores al empezar:

| Error | Cuándo |
|---|---|
| `Invalid` | `track_id` no tiene la forma de un SHA-256. |
| `NotFound` | Ningún almacén que respondió tiene el manifiesto y no respondieron menos de N, o algún almacén que respondió tiene una lápida de la pista o de su original. El error indica cuál de los dos casos es. |
| `Unavailable` | Ningún almacén que respondió tiene el manifiesto, pero no respondieron N o más: el sistema no puede afirmar que no exista. |

La regla que separa `NotFound` de `Unavailable` es la misma que define `complete` en `search`: solo se afirma que algo no existe cuando, si existiera, alguno de los almacenes que respondieron lo tendría (ver «Cuándo se responde «no existe» y cuándo «no disponible»»).

**Durante la reproducción.** La sesión emite estos eventos, cada uno con el instante (segundos desde que empezó la sesión, con un reloj monótono), el número de segmento y el `op_id`. Quien la usa puede suscribirse y recibirlos mientras ocurren, en orden; la orden `dtn play` y el panel muestran exactamente los mismos:

| Evento | Significado |
|---|---|
| `started` | Hay `DTN_PREROLL_SECONDS` de audio recibidos y empieza a sonar. Incluye el tiempo hasta el inicio y `withdrawal_checked`, que vale `false` si no se pudo comprobar que la pista no está retirada. |
| `segment_received` | Llegó un segmento. Incluye el almacén que lo entregó y cuánto tardó desde que se pidió, contando los reintentos (`wait_ms`). Los segmentos se piden en paralelo, así que pueden llegar en otro orden; se reproducen siempre en el del manifiesto. |
| `source_switch` | Un segmento se obtuvo de un almacén que no es el primero de su orden de colocación. Cada segmento tiene su propio orden, así que ningún almacén sirve la pista entera (ver «En qué almacenes se coloca cada réplica»). Incluye el almacén preferido, el que entregó el segmento y el motivo: el preferido estaba marcado como sospechoso, respondió con error, entregó datos dañados (`Corrupt`), o la petición duplicada respondió antes (ver «De qué réplica se lee»). |
| `stall_start` / `stall_end` | **Corte**: la salida de audio necesitó muestras y no había. `stall_end` incluye la duración del corte. |
| `finished` | Se entregaron todos los segmentos del manifiesto. |
| `failed` | Pasaron `DTN_GIVE_UP_SECONDS` sin conseguir un segmento (`Unavailable`), o un segmento no existe en ningún almacén (`NotFound`), lo que termina la sesión enseguida (ver «Qué hace el reproductor cuando una lectura falla»). También si la salida de audio no se puede abrir, por ejemplo sin tarjeta de sonido (`Unavailable`). Incluye la clase del error y su mensaje. |
| `paused` / `resumed` | Quien la usa la pausó o la reanudó. Incluyen la posición, que es la misma en los dos. |
| `stopped` | Quien la usa la detuvo con `stop()`. |

**Estado.** En cualquier momento la sesión informa de su estado (`buffering`, `playing`, `stalled`, `paused` o cómo terminó), la posición de reproducción y los segundos de audio recibidos por delante de ella.

**Detener.** `stop()` termina la sesión enseguida con `stopped`, libera el decodificador y la salida de audio, y deja su resumen. No es una pausa: la sesión no se reanuda.

**Pausar.** `pause()` congela la posición: la salida recibe silencio y la sesión sigue pidiendo segmentos hasta llenar el búfer por delante de esa posición, así que `resume()` continúa sin esperar. El tiempo en pausa no cuenta como corte: si se pausa durante un corte, el corte queda suspendido y al reanudar sigue siendo el mismo. Una lectura que ya estaba fallando sigue contando su plazo durante la pausa, así que la sesión puede terminar con `failed` estando en pausa.

Al terminar, la sesión da un resumen: tiempo hasta el inicio, número de cortes, duración total de los cortes, número de cambios de fuente y segmentos obtenidos de cada almacén. Estos datos son la evidencia de los experimentos de la Fase 3.

**Cambios de fuente, indisponibilidad y recuperación**, que el P10 pide definir:

- **Cambio de fuente:** el usuario no lo nota si se cumple la condición `d + tiempo de lectura de otra réplica < audio en el búfer` (ver «Qué hace el reproductor cuando una lectura falla»). Solo queda registrado como `source_switch`.
- **Indisponibilidad temporal:** si ninguna réplica responde, el cliente reintenta mientras quede audio en el búfer. Si el búfer se vacía, la reproducción **se detiene a esperar** (un corte, `stall_start`), sin saltar audio y sin terminar. No es la pausa de `pause()`: esta la causa el sistema y cuenta como corte.
- **Recuperación:** en cuanto llega el segmento que faltaba y hay `DTN_RESUME_SECONDS` de audio, la reproducción **se reanuda sola** desde el punto exacto donde se detuvo (`stall_end`). Si la recuperación tarda más de `DTN_GIVE_UP_SECONDS`, termina con `failed`.

**Garantías**

| Tipo | Declaración |
|---|---|
| Corrección | El audio entregado al decodificador es idéntico byte a byte a la versión guardada al subir, en orden, sin repetir y sin saltar ningún segmento; o la reproducción termina con error. |
| Objetivo | Con como mucho 2 almacenes caídos, la reproducción no tiene cortes, siempre que se cumpla la condición del búfer. |
| Límite | Si ninguna réplica de un segmento responde durante `DTN_GIVE_UP_SECONDS`, la reproducción termina con `Unavailable`. |
| Límite | Si un segmento no existe en ningún almacén, la reproducción termina enseguida con `NotFound`. |
| Límite | Si al empezar no respondieron N almacenes o más, puede sonar una pista retirada. `started` lo indica con `withdrawal_checked = false`. |
| Semántica | Retirar la pista durante la reproducción no la interrumpe: termina normalmente. |
| Corrección | El tiempo en pausa nunca cuenta como corte, y pausar no cambia el audio entregado. |
| Límite | Una lectura que ya estaba fallando sigue contando `DTN_GIVE_UP_SECONDS` durante la pausa: la sesión puede terminar con `failed` en pausa. |

**Fuera de alcance en la Fase 1:** saltar a un punto de la pista. Los segmentos se decodifican por separado, así que añadirlo más adelante no cambia nada de lo anterior.

### 3.4 `withdraw(track_id, reason, only_track) → ok`

Retira de forma definitiva (ver «Cómo se retira una pista»). Tiene dos alcances:

| Alcance | Cuándo se usa | Qué deja de estar disponible |
|---|---|---|
| La grabación (por defecto) | No hay derecho a publicar ese audio | La pista y cualquier otra con el mismo archivo original, ya subida o que se suba después |
| Solo la pista (`only_track`) | El audio está bien y sus metadatos no | Esa pista. La misma grabación se puede subir con otros metadatos |

**Entrada:** `track_id` y `reason`, un texto no vacío de como mucho 200 caracteres, en NFC y sin espacios en los extremos, que queda guardado en la lápida; y `only_track`, falso si no se indica. El límite de `reason` mantiene pequeñas las lápidas, que se copian a todos los almacenes.

**Qué ocurre**

1. Se obtiene el manifiesto, con la misma regla que `play`.
2. Se buscan lápidas de la pista o de su archivo original. Si lo que se pide ya está cubierto, responde `ok` sin escribir nada: la retirada de la grabación solo la cubre otra de la grabación, y la de solo la pista, cualquiera de las dos.
3. Si no, se guarda una lápida en todos los almacenes que responden, con el `track_id` y `reason`; la de la grabación lleva además el hash del archivo original. Responde `ok` en cuanto la tienen N, y la reparación la copia después a los que faltan (ver «Cómo se retira una pista»).

**Resultados**

| Resultado | Cuándo |
|---|---|
| `ok` | La lápida tiene al menos N réplicas, o lo que se pide ya estaba retirado. |
| `Invalid` | `track_id` mal formado, o `reason` vacío o de más de 200 caracteres. |
| `NotFound` | La pista no existe, con la misma regla que `play`. |
| `Unavailable` | No se pudo guardar la lápida con N réplicas. **Resultado incierto:** la pista puede haber quedado retirada. Repetir es seguro. |

**Garantías**

| Tipo | Declaración |
|---|---|
| Corrección | Con como mucho 2 almacenes caídos, una pista cuya retirada se confirmó no aparece en ninguna búsqueda completa posterior y no se puede empezar a reproducir. |
| Corrección | Si se retira la grabación, la garantía anterior vale también para cualquier otra pista con el mismo archivo original, ya subida o que se suba después. |
| Corrección | Retirar solo una pista no retira ninguna otra. |
| Objetivo | La reparación copia cada lápida a todos los almacenes. Desde entonces basta con que responda un almacén para que la retirada se vea en `search` y `play`, aunque haya más de 2 caídos. |
| Límite | El archivo original se reconoce por su hash: quien lo recodifique o lo modifique puede volver a subir la misma grabación. |
| Límite | La retirada de solo la pista no protege una licencia: el audio se puede volver a publicar. |
| Supuesto | Una retirada no se deshace. |
| Corrección | Solo un cliente con el papel `curator` puede retirar una pista (§ 2.7; ver «Quién puede retirar una pista»). |

---

## 4. Resumen por número de almacenes caídos

| Almacenes caídos | `upload` | `search` / `list` | `play` | `withdraw` |
|---|---|---|---|---|
| 0, 1 o 2 | Funciona. | Funciona, `complete = true`. | Funciona, sin cortes si se cumple la condición del búfer. | Funciona. |
| 3 o más | `Unavailable`, resultado incierto. | Devuelve lo encontrado con `complete = false`. | Las pistas con alguna réplica viva del manifiesto y de cada segmento suenan, aunque no se pueda comprobar que no estén retiradas (`withdrawal_checked = false`). Las demás terminan en `Unavailable`. | `Unavailable`, resultado incierto. |

Un almacén que no responde cuenta como caído, sea porque se detuvo su proceso o su nodo entero, porque un fallo de red o una partición lo separa del cliente o porque se pierden sus mensajes. Las garantías de cada fila valen contando todos los almacenes que el cliente no alcanza. Dos clientes que alcanzan almacenes distintos nunca reciben datos contradictorios, porque los objetos no cambian: como mucho, uno ve algo que el otro todavía no ve.

En ningún caso el sistema entrega audio distinto del subido ni muestra como completa una búsqueda que no lo es.

**Particiones.** Durante una partición, cada cliente está en la fila que corresponde a los almacenes que alcanza. Como subir y retirar necesitan N = 3 de los 5, solo los clientes de un lado pueden hacerlo. Al sanar, la reparación lleva a todos los almacenes las lápidas y las réplicas que falten (ver «Qué pasa durante una partición»).

---

## 5. Lo que este contrato no promete

- **Editar** una pista: se sube de nuevo y se retira la anterior sola.
- **Varias calidades** ni adaptación al ancho de banda.
- Tolerancia a **almacenes maliciosos** o con fallos arbitrarios. Los hashes detectan datos incorrectos, pero no que un almacén oculte datos.
- Tolerancia al **fallo de la máquina física** que aloja todos los nodos.
- **Revocar** un certificado antes de volver a crear todos, ni **cuotas** de espacio por cliente.

---

## 6. Interfaz de línea de comandos y panel web

Es la forma de usar el sistema a mano y desde los guiones de experimentos (ver «Cómo se usa el sistema desde fuera»). Los códigos de salida permiten a un guion distinguir los errores sin leer texto.

```text
dtn upload FILE --title T --artist A --license L     → imprime el track_id
dtn search TEXTO                                     → una línea por pista + estado de completitud
dtn list                                             → igual que search sin texto
dtn play TRACK_ID [--headless]                       → eventos de la sesión, uno por línea, y el resumen
dtn withdraw TRACK_ID --reason MOTIVO [--only-track]
```

| Código de salida | Significado |
|---|---|
| 0 | Éxito. En `search` y `list`, también si el resultado está incompleto, que se indica en la salida. |
| 2 | `Invalid` |
| 3 | `NotFound` |
| 4 | `Unavailable` (en `upload` y `withdraw`, resultado incierto). También cuando no hay almacenes en marcha a los que conectarse: entonces no se intentó nada. En la versión nativa, `search` y `list` nunca terminan así: responden un resultado vacío e incompleto (§ 3.2). |
| 5 | `Conflict` |
| 6 | `Forbidden` |
| 1 | Cualquier otro final: un error de configuración (por ejemplo, un S o un N distintos de los de los almacenes, o un certificado que falta o no es válido), una operación que todavía no existe o un error del propio programa. |

En `play`, el código dice cómo terminó la sesión: 0 si terminó con `finished`, el código de su error si terminó con `failed` (3 si se perdió un segmento, 4 si no hubo réplicas durante `DTN_GIVE_UP_SECONDS`) y 130 si se detuvo con Ctrl-C.

Toda salida tiene también una versión en JSON (`--json`) para procesarla en los experimentos. En `play`, un objeto por evento y uno final con el resumen.

Cada orden deja además un registro, con su configuración y cada operación con su `op_id`, en el archivo `DTN_LOG_FILE`. Ese registro nunca se mezcla con la salida; con `-v` se muestra también en la salida de errores.

**Panel web.** `python -m dtn.panel` en el prototipo y `dtn panel` en la versión nativa ofrecen las mismas operaciones desde un navegador, más pausar y continuar, y muestran los mismos eventos de `play`, con el mismo contenido que `--json`. Solo atienden a la propia máquina. Un error de una operación llega con su clase y su `op_id`, como aquí (ver «Cómo se usa el sistema desde un navegador»).

---

## 7. Interfaz de un almacén

Las secciones anteriores describen lo que ve quien usa el sistema. Esta describe la frontera entre el cliente y cada almacén. Es una interfaz interna: no se congela con el resto del contrato y puede cambiar si una implementación lo necesita, siempre que se sigan cumpliendo las secciones anteriores. En el prototipo son métodos de un actor; en la versión nativa, peticiones por la red. Su significado y sus errores son los mismos en ambos casos. La usan la biblioteca del cliente y la reparación (un agente en el prototipo, cada almacén en la versión nativa), nunca una persona.

### 7.1 Reglas comunes

- **Identificadores.** Todo `id` o `track_id` debe tener la forma de un SHA-256 en hexadecimal y en minúsculas. Si no la tiene: `Invalid`, antes de tocar el disco.
- **Integridad.** Un almacén nunca entrega un objeto cuyo hash no coincide con su identificador (ver «Cómo se detecta la corrupción»).
- **Saturación.** Con `DTN_STORE_CONCURRENCY` peticiones en curso, la siguiente se rechaza en el acto con `Unavailable`, indicando saturación. Al leer, el cliente pide entonces a otra réplica; al escribir, reintenta el mismo almacén con espera exponencial, para que la réplica quede en su sitio (ver «Qué hace un almacén cuando está al máximo de peticiones»).
- **Registro.** Toda petición lleva el identificador de la operación que la origina. El almacén registra su llegada antes de procesarla y su respuesta después, con su nombre lógico (principio P7).
- **Repetición segura.** Todas las operaciones de esta interfaz se pueden repetir sin cambiar el resultado.

### 7.2 Operaciones

#### `put(id, data) → {stored: "new" | "existing"}`

Guarda un objeto.

1. Si `sha256(data) ≠ id`: `Invalid`, y no se guarda nada.
2. Si el almacén ya tiene el objeto y su copia es válida, no lo reescribe, y puede responder sin esperar a recibir `data`: renueva su antigüedad, que solo se guarda en memoria (ver `delete_if_older`), y responde `existing` (ver «Qué se hace con los objetos que nadie usa»).
3. Si no lo tiene, o su copia estaba dañada, lo escribe en un archivo temporal, fuerza la escritura, lo renombra y fuerza la carpeta. Solo entonces responde `new` (ver «Cómo guarda un almacén sus objetos»).
4. Si el objeto es un manifiesto o una lápida, lo añade a su índice (ver «Cómo se escriben los manifiestos y las lápidas»).

| Error | Cuándo |
|---|---|
| `Invalid` | `id` mal formado, o `data` no corresponde a `id`. |
| `Unavailable` | Saturación o error de disco. El objeto puede haber quedado guardado; repetir es seguro. |

| Tipo | Declaración |
|---|---|
| Corrección | Si `put` responde, el objeto sobrevive a la caída y el reinicio del almacén. |

#### `get(id) → data`

Entrega un objeto.

| Resultado | Cuándo |
|---|---|
| `data` | El almacén tiene el objeto y su hash coincide. |
| `NotFound` | No lo tiene, o lo tenía en cuarentena. |
| `Corrupt` | Lo tenía, pero al leerlo el hash no coincide. Lo aparta a cuarentena antes de responder, así que la siguiente petición recibe `NotFound`. |
| `Invalid` | `id` mal formado. |
| `Unavailable` | Saturación o error de disco. |

#### `inventory() → [{id, bytes, age_seconds, kind}]`

Lista los objetos que guarda: su tamaño, su antigüedad, con la definición de `delete_if_older`, y su tipo: `manifest`, `tombstone` o `data` (segmentos y originales). El agente de reparación necesita el tipo para copiar las lápidas a todos los almacenes y para no borrar nunca manifiestos ni lápidas. No incluye los objetos en cuarentena. Es una foto: un objeto escrito mientras se responde puede aparecer o no. El agente de reparación la recibe dentro de `survey`; sola, la usan los guiones de diagnóstico.

#### `search(query) → {manifests: [{track_id, manifest}], tombstoned: [{track_id, original}]}`

Aplica la regla de búsqueda a sus manifiestos (ver «Cómo se busca una pista») y devuelve los que coinciden, cada uno con su identificador. Devuelve además el `track_id` y el `original` de **todas** las lápidas que guarda, porque la lápida de una pista puede estar en un almacén distinto de su manifiesto, o ser de otra pista con el mismo archivo original. Las lápidas de solo una pista no llevan `original`. Los manifiestos salen de su índice en memoria, que solo contiene copias cuyo hash se comprobó al guardarlas o al arrancar el almacén, así que lo devuelto nunca está dañado. No vuelve a leer el disco en cada búsqueda: si después se daña el archivo de un manifiesto, lo detectan la siguiente lectura o la revisión periódica, que lo apartan (ver «Cómo se detecta la corrupción»).

| Error | Cuándo |
|---|---|
| `Invalid` | Consulta de más de 200 caracteres. |
| `Unavailable` | Saturación. |

#### `survey() → {inventory: [{id, bytes, age_seconds, kind}], manifests: [{track_id, manifest}], tombstoned: [{track_id, original}]}`

Devuelve en una sola respuesta todo lo que el agente de reparación necesita de un almacén: su inventario, con el formato de `inventory`, todos sus manifiestos y el `track_id` y el `original` de todas sus lápidas, como `search` con la consulta vacía. Las tres partes se toman en el mismo instante, así que todo manifiesto que aparece en el inventario está también entre los manifiestos devueltos: si faltara, sus segmentos parecerían sin uso. Es una sola petición para que un almacén que no responde solo le cueste al agente un plazo y solo se quede fuera él (ver «Cómo se recupera la redundancia perdida»).

| Error | Cuándo |
|---|---|
| `Unavailable` | Saturación. |

#### `tombstones(track_id, original) → [tombstone]`

Devuelve las lápidas que guarda de esa pista o de ese archivo original, normalmente ninguna o una. Cada lápida lleva `track_id` y `reason`; las de la grabación, además, `original`, y las de solo una pista, `scope`. Una lista vacía es una respuesta válida, no un error: significa «yo no tengo ninguna». El cliente decide con la regla de «Cómo encuentra el cliente la lápida de una pista».

#### `delete_if_older(id, seconds) → {deleted: bool, reason: "deleted" | "recent" | "absent"}`

Borra el objeto solo si su antigüedad supera `seconds`. La antigüedad es el tiempo transcurrido desde su última escritura o desde que arrancó el almacén, lo que sea más reciente, medido con un reloj monótono. No depende de la hora del sistema ni se guarda en disco. La comprobación y el borrado se hacen sin que ninguna escritura del mismo objeto pueda colarse entre ambos (ver «Cómo borra un almacén un objeto sin uso»). Solo la usa la limpieza: en el prototipo la pide el agente de reparación; en la versión nativa, cada almacén la aplica a sus propias copias.

| Resultado | Significado |
|---|---|
| `deleted` | Se borró. |
| `recent` | Se conservó, porque su antigüedad no supera `seconds`. |
| `absent` | No lo tenía. Repetir un borrado ya hecho da este resultado. |

| Tipo | Declaración |
|---|---|
| Corrección | Un objeto escrito hace menos de `seconds` nunca se borra, aunque el almacén se reinicie entre medias o cambie la hora del sistema. |
| Límite | Tras cada reinicio, todos los objetos vuelven a tener antigüedad 0: un almacén que se reinicia más a menudo que `seconds` no borra nada. |

#### `ping() → {store, incarnation, objects, num_stores, replicas}`

Responde con su nombre lógico, un identificador de esta ejecución del proceso, que cambia en cada reinicio (principio P1: nunca identifica al almacén, solo a su ejecución), el número de objetos que guarda y los valores de S y N con que arrancó. No toca el disco. La usan el detector de fallos para readmitir almacenes sospechosos, el agente de reparación para notar que un almacén cayó o volvió (ver «Cómo se recupera la redundancia perdida»), los clientes al conectarse para comprobar que usan el mismo S y el mismo N (ver «Cómo sabe cada cliente qué almacenes existen») y los guiones de diagnóstico.

#### `stats() → {store, incarnation, uptime, objects, bytes, in_flight, in_background, rejected, calls, repair}`

Solo en la versión nativa. Responde cómo está el almacén desde que arrancó: peticiones en curso (en total y de fondo), rechazos por saturación, peticiones por tipo con sus resultados y su latencia, y lo que hizo la reparación. Como `ping`, no se rechaza por saturación. La usan los guiones de diagnóstico y los experimentos (ver «Cómo se observa el sistema»).

---

## 8. Correspondencia con `decisions.md`

| Parte del contrato | Secciones de `decisions.md` |
|---|---|
| § 1 Conceptos | «Qué debe hacer el sistema», «Dónde viven los metadatos de cada pista», «Cuándo se considera completa una subida», «Cómo se retira una pista», «Cuánto puede durar una operación» |
| § 2.2 Resultado incierto, § 3.1 `upload` | «Cuándo se considera completa una subida», «Cómo se escribe durante una subida», «Cómo se divide el audio en fragmentos», «Qué pasa al volver a subir una pista retirada» |
| § 2.3 Plazos | «Cuánto puede durar una operación», «Cómo se detecta que un almacén falla» |
| § 2.4 Repetición segura | «Cuándo se considera completa una subida», «Cómo guarda un almacén sus objetos», «Cómo se garantiza que repetir una subida produzca lo mismo» |
| § 3.2 `search` / `list` | «Dónde viven los metadatos de cada pista», «Cómo se busca una pista», «Qué interfaz se ofrece» |
| § 3.3 `play` | «Cómo se reproduce una pista», «Cuánto audio se pide por adelantado», «De qué réplica se lee», «Cómo se detecta que un almacén falla», «Qué hace el reproductor cuando una lectura falla», «Cómo encuentra el cliente la lápida de una pista», «Cuándo se responde «no existe» y cuándo «no disponible»», «Cómo se usa el sistema desde fuera», «Cómo se usa el sistema desde un navegador» |
| § 3.4 `withdraw` | «Cómo se retira una pista», «Quién puede retirar una pista», «Cómo encuentra el cliente la lápida de una pista», «Cuándo se responde «no existe» y cuándo «no disponible»» |
| § 4 Resumen | «Qué debe hacer el sistema», «Cuántas copias guardar de cada objeto y en cuántos almacenes», «En qué almacenes se coloca cada réplica» |
| § 6 Línea de comandos y panel web | «Cómo se usa el sistema desde fuera», «Cómo se usa el sistema desde un navegador» |
| § 7 Interfaz de un almacén | «Qué interfaz se ofrece», «Cómo guarda un almacén sus objetos», «Cómo se detecta la corrupción», «Cómo se escriben los manifiestos y las lápidas», «Cómo encuentra el cliente la lápida de una pista», «Qué hace un almacén cuando está al máximo de peticiones», «Cómo borra un almacén un objeto sin uso», «Cómo se recupera la redundancia perdida» |
