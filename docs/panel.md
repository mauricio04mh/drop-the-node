# Guía del panel web

Cómo se usa el panel y cómo se lee lo que muestra. El porqué de su diseño, lo que garantiza y lo que no, está en `decisions.md` («Cómo se usa el sistema desde un navegador»); esta guía no lo repite.

El panel es la pantalla desde la que se escucha música y se comprueba, provocando a mano los fallos del «Modelo de fallos», que el sistema los tolera como dicen los documentos rectores. El audio suena desde el proceso del panel, por los altavoces del ordenador; la página solo muestra y controla.

## Arrancarlo

Desde `prototype/`, con el entorno de Python activado:

```bash
ray start --head                 # si se queda esperando al GCS en :6379, añade --port=6380 (ver README)
python -m dtn.admin start        # los cinco almacenes y el agente de reparación
python -m dtn.panel              # o --headless en una máquina sin tarjeta de sonido
```

Y abrir http://127.0.0.1:8410 en un navegador de la misma máquina. El panel no atiende a otras máquinas.

El registro (configuración, órdenes recibidas y fallos provocados, cada uno con su hora) sale por la terminal y se añade a `logs/dtn.log`. Ctrl-C cierra el panel; los almacenes siguen en marcha hasta `python -m dtn.admin stop`.

## Arrancarlo en la versión nativa

Desde `native/`, con los nodos en marcha (`deploy/cluster.sh up`):

```bash
CGO_ENABLED=1 go build -tags portaudio -o bin/ ./cmd/dtn
eval "$(deploy/cluster.sh env listener)"
bin/dtn panel --with uploader --with curator --faults deploy/cluster.sh
```

Y abrir http://127.0.0.1:8410 (`--port` cambia el puerto).

- **Permisos.** Cada `--with` añade un certificado: `uploader` permite subir y `curator`, retirar. Sin ellos, el panel busca y reproduce.
- **Sonido.** Necesita PortAudio (en Ubuntu, el paquete `portaudio19-dev`). Para usar el panel sin sonido, basta con compilar sin `-tags portaudio` o arrancarlo con `--headless`.
- **Fallos.** `--faults` añade a cada tarjeta de «Sistema» los botones de la tabla siguiente. Sin esa opción no aparecen, y los fallos se provocan desde una terminal.
- **Qué mirar.** En «Sistema», la tarjeta resaltada es el almacén que entregó el último segmento. Al apagar su nodo pasa a «no responde», y los segmentos que le tocaban llegan de otros almacenes, enmarcados.

| Botón | Qué hace | Orden de `cluster.sh` |
|---|---|---|
| Apagar nodo / Encender nodo | Para el nodo entero, como un corte de corriente. Vuelve con el disco que tenía | `kill`, `start` |
| Matar proceso | Mata solo el almacén; su supervisor lo relanza | `crash` |
| Colgar / Despertar | El almacén sigue vivo, pero no contesta | `freeze`, `resume` |
| Aislar | Ni el cliente ni los demás almacenes llegan a él. Se puede aislar más de uno; cada uno queda solo | `partition` |
| Ralentizar | Todo lo que envía el nodo tarda 300 ms más | `netem` |
| Dañar copia | Cambia un byte de su copia del próximo segmento que serviría. Necesita una pista sonando | `corrupt` |
| Vaciar disco | Apaga el nodo y lo arranca con el disco vacío. Pide confirmación | `lose-disk` |
| Reparar la red | Deshace todos los aislamientos y retrasos | `heal` |

Una etiqueta en la tarjeta recuerda el fallo que sigue activo. El panel solo conoce los que provocó él: si un almacén no responde y no tiene etiqueta, el fallo viene de otro sitio o el almacén está arrancando. Al cerrar el panel, los fallos siguen activos.

No hay botón para reparar las copias: cada almacén lo hace por su cuenta.

El resto de esta guía describe el panel del prototipo. La vista «Escuchar» es igual en los dos, salvo que en la versión nativa se puede retirar también una sola pista, para corregir sus datos.

## Vista «Escuchar»

- **Biblioteca.** Busca por palabras del título o del artista; sin texto, lista todo. Si algún almacén no respondió, aparece «Resultado incompleto» con sus nombres: puede haber pistas que no se ven (contrato § 3.2).
- **Subir una pista.** Archivo, título, artista y licencia, los cuatro obligatorios. «Subida confirmada» significa que la pista está guardada en al menos N = 3 almacenes. «Resultado incierto (`Unavailable`)» significa que no se sabe si quedó guardada: repetir la subida es seguro, porque el mismo audio da la misma pista (contrato § 3.1).
- **Reproducir.** Abajo aparece la barra de reproducción: título, estado, posición y duración, y una barra con lo que ya sonó (azul oscuro) y el audio que hay en el búfer por delante (azul claro).
  - **Estados:** «cargando» (todavía no hay audio suficiente para empezar), «sonando», «corte» (el búfer se vació y espera datos), «en pausa», y al final «terminada», «fallida» o «detenida».
  - **❚❚ Pausa / ▶ Continuar** congela la posición sin cerrar la sesión. **Detener** la cierra: volver a reproducir empieza desde el principio.
  - Reproducir otra pista detiene la que suena.
- **Retirar.** Pide un motivo y una segunda confirmación, porque no se puede deshacer: la pista desaparece de búsquedas y listados y ya no se puede reproducir (contrato § 3.4).

Cuando algo falla, un aviso dice la clase de error del contrato, el mensaje y el `op_id`, con el que se encuentra la operación en `logs/dtn.log` y en los registros de los almacenes.

## Vista «Sistema»

### Almacenes

Una tarjeta por almacén, cada uno con su color:

- **Estado:** «en marcha», «congelado» o «no responde», con el motivo debajo (por ejemplo, «reiniciándose» justo después de un `kill -9`).
- **Objetos y encarnación.** La encarnación cambia cada vez que el proceso arranca de nuevo: tras un `kill -9`, el número nuevo demuestra que Ray lo reinició.
- **Con una pista sonando:** «servirá N de los segmentos pendientes» en los almacenes vivos, y «era el preferido de N pendientes; los servirá otra réplica» en los que no responden.
- **Resaltado:** el almacén vivo que va a servir más segmentos pendientes. Es el que más cambios de fuente provocaría si fallara.

Los botones de cada tarjeta provocan los fallos del «Modelo de fallos» (`decisions.md`), con la misma orden que `python -m dtn.admin`:

| Botón | Fallo del modelo | Qué hace |
|---|---|---|
| `kill -9` | Caída de proceso con recuperación | Mata el proceso; Ray lo reinicia en unos 0,5 s con sus datos |
| Congelar / Reanudar | Almacén inaccesible (o lento sin límite) | Lo detiene sin matarlo: sigue vivo pero no responde a nada, hasta reanudarlo |
| Dañar copia | Corrupción en disco | Cambia un byte de su copia del próximo segmento que serviría |

**Ronda de reparación** la lanza en el momento. El informe debajo dice el motivo de la última ronda, los objetos revisados, las copias hechas y fallidas, los objetos borrados, los almacenes que no respondieron y los que se dieron por perdidos. El agente también hace rondas solo cada 30 s y cuando un almacén cambia de estado.

### Reproducción en vivo

- **Estado, Búfer, Cambios de fuente, Cortes y Hasta sonar** (tiempo desde que se pidió la pista hasta el primer sonido).
- **La tira de segmentos.** Una casilla por segmento de 2 s, en orden.
  - Gris: todavía no ha llegado.
  - Del color de un almacén: llegó de ese almacén.
  - **Enmarcada:** llegó de otro almacén que el preferido. Hubo un cambio de fuente, y su motivo está en los eventos.
  - **La raya bajo una casilla** marca lo que suena.

  Pasando el ratón por una casilla se ve quién la entregó y quién era el preferido.
- **Resumen**, al terminar: resultado, segmentos entregados, cortes y su duración, cambios de fuente, segmentos por almacén y `op_id`.

### Eventos de la sesión

Los mismos eventos que imprime `dtn play --json`, del más reciente al más antiguo, con su tiempo desde el inicio de la sesión (contrato § 3.3). En amarillo los cambios de fuente, con su motivo: `hedged` (la petición duplicada respondió antes), `error`, `suspect` (el preferido ya era sospechoso) o `corrupt`. En rojo los cortes y el fallo.

## Recorrido para demostrar cada fallo

Con una pista de más de un minuto sonando y la vista «Sistema» abierta. Cada paso dice qué hacer, qué debería verse y qué compromiso de los documentos comprueba. Al terminar cada uno, deja todo como estaba: reanuda lo congelado.

**1. Caída de un proceso.** Pulsa `kill -9` en el almacén resaltado.
La tarjeta vuelve a «en marcha» con otra encarnación en menos de un segundo; como el panel consulta los almacenes cada 2 s, puede que ni se vea el momento en que no respondía. Lo normal es que la tira no muestre ninguna casilla enmarcada: el reinicio termina antes de la siguiente petición (experimento E1, caso F1). Comprueba: «Qué pasa cuando un almacén cae y vuelve».

**2. Un almacén colgado.** Pulsa **Congelar** en el almacén resaltado.
La tarjeta pasa a «congelado» y el resaltado salta a otro almacén. Las casillas que le tocaban llegan enmarcadas, con motivo `hedged`, y no hay cortes: la petición duplicada resuelve cada lectura en milisegundos. Pulsa **Reanudar** y vuelve a servir. Comprueba: «Qué hace el reproductor cuando una lectura falla» (0 cortes con hasta 2 almacenes caídos).
*Variante:* déjalo congelado más de 60 s. La ronda de reparación siguiente lo da por perdido y hace copias en los demás. Comprueba: «Cómo se recupera la redundancia perdida».

**3. Una copia dañada.** Pulsa **Dañar copia** en un almacén vivo con segmentos pendientes. El aviso dice qué segmento dañó.
Cuando ese segmento se pide, llega enmarcado, con motivo `corrupt` en los eventos, y sin corte. Después, **Ronda de reparación** hace una copia nueva. Comprueba: «Cómo se detecta la corrupción» (un almacén nunca entrega un objeto dañado).

**4. Dos almacenes a la vez.** Congela dos almacenes.
Sigue sin haber cortes: es el máximo que se promete tolerar (F = 2). Comprueba: «Cuántas copias guardar…».

**5. Más allá del límite.** Sube una pista nueva, para que cada segmento tenga exactamente sus 3 copias, y reprodúcela. Congela tres almacenes.
Si algún segmento pendiente tiene sus 3 copias en esos tres, la tira se detiene ahí. La reproducción sigue mientras dura el búfer (16 s), después hay un corte, y a los `DTN_GIVE_UP_SECONDS` (30 s) de pedir ese segmento termina con `Unavailable`, sin saltarse nada. Si reanudas antes, el corte termina y la pista sigue. Comprueba el límite declarado en «Qué hace el reproductor cuando una lectura falla».

## Si algo no va

- **La página carga pero la biblioteca sale vacía y nada responde.** Algún navegador bloquea las peticiones de la página a `127.0.0.1`; el navegador integrado de la aplicación de Claude es uno de ellos. Usa un navegador normal.
- **«No Ray cluster is running» o «the stores are not running».** Falta `ray start --head` o `python -m dtn.admin start`.
- **Quedó un almacén congelado al cerrar el panel.** `python -m dtn.admin resume store-N` lo reanuda; `python -m dtn.admin stop` también los reanuda antes de pararlos.
