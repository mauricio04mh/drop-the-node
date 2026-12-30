# Informe, parte 1: servicio, arquitectura y componentes

Esta parte describe la versión nativa, en Go: qué servicio ofrece y qué garantiza, qué procesos la forman y cómo se comunican, qué hace cada componente, cómo responde a las diecisiete decisiones que pide el curso y qué ponía Ray que ahora pone código propio. La [parte 2](2-operacion-y-fallos.md) del informe sigue una operación de principio a fin y explica los fallos dobles.

El documento rector es [decisions.md](../decisions.md): aquí se resume cada decisión y se remite a su sección, citada entre comillas («…»). Lo que no se repite aquí (alternativas, costes, mediciones) está allí. Las rutas de código son relativas a `native/`. Los valores son los de por defecto. El prototipo sobre Ray solo aparece donde hace algo distinto.

Notación: **S** = 5 almacenes, **N** = 3 réplicas por objeto, **F** = 2 componentes caídos a la vez.

---

## 1. Servicio y garantías

### Quién usa el sistema

- **Personas** que suben, buscan, escuchan y retiran música con licencia adecuada, con la orden `dtn`.
- **Guiones y experimentos**, que lanzan `dtn --json` y distinguen cada resultado por el código de salida.
- **El operador** de la máquina que aloja los nodos, que arranca el sistema, emite los certificados, provoca los fallos y reúne los registros con `deploy/cluster.sh`.

Cada cliente se identifica con un certificado que lleva un papel (ver «Quién puede hacer qué»): `listener` busca, lista y reproduce; `uploader` además sube; `curator` además retira; `admin` además consulta las estadísticas de los almacenes.

### Operaciones y lo que observa el cliente

| Operación | Papel | Si sale bien | Errores |
|---|---|---|---|
| `dtn upload FILE --title T --artist A --license L` | `uploader` | El identificador de la pista, solo cuando está **confirmada**: todos sus objetos, el manifiesto el último, tienen 3 réplicas. | `Invalid`; `Conflict` si la pista o su grabación están retiradas; `Unavailable`, con resultado incierto; `Forbidden`. |
| `dtn search TEXTO`, `dtn list` | Cualquiera | Las pistas visibles y no retiradas, en orden por artista, título e identificador, y si el resultado es **completo** (dejaron de responder menos de N almacenes) con la lista de los que no respondieron. | `Invalid` (consulta de más de 200 caracteres). Nunca falla por falta de almacenes. |
| `dtn play TRACK_ID [--headless]` | Cualquiera | Una línea por evento (`started`, `segment_received`, `source_switch`, `stall_start`, `stall_end`, `finished`…) y un resumen con cortes, cambios de fuente y segmentos de cada almacén. `started` dice si se pudo comprobar la retirada (`withdrawal_checked`). Sin `--headless` además suena, si `dtn` se compiló con `-tags portaudio` (3.6). | `Invalid`; `NotFound` si no existe o está retirada; `Unavailable`, también sin `--headless` en un `dtn` compilado sin sonido. |
| `dtn withdraw TRACK_ID --reason R [--only-track]` | `curator` | Nada. Si lo pedido ya estaba retirado, no escribe nada y responde éxito. | `Invalid`, `NotFound`, `Unavailable` con resultado incierto, `Forbidden`. |

**Códigos de salida** (ver «Cómo se usa el sistema desde fuera»): 0 éxito, también con un resultado incompleto, que se indica en la salida; 2 `Invalid`; 3 `NotFound`; 4 `Unavailable`; 5 `Conflict`; 6 `Forbidden`; 1 cualquier otro final, incluido un error de configuración. En `play`, el código dice cómo terminó la sesión: 0 con `finished`, el de su error con `failed` y 130 si se detuvo con Ctrl-C. Lo aplican `exitCodes`, `report` y `play` en `cmd/dtn/main.go`.

**Identificador de operación.** Todo error lleva el `op_id` de su operación, salvo los que se producen antes de que empiece: un error de configuración, que no haya almacenes en marcha o un papel que no permite la operación. Esos lo dan nulo (`report` solo lo escribe si el error lo trae), y por eso un `Unavailable` sin `op_id` nunca deja un resultado incierto: no se intentó nada.

### Modelo de fallos

Se toleran (ver «Qué debe hacer el sistema», «Modelo de fallos»): caídas de proceso con recuperación, caídas de nodo (con su disco, sin él o para siempre), lentitud, pérdida de mensajes, particiones y corrupción en disco. Un almacén que no responde cuenta como caído. No se toleran fallos bizantinos ni un fallo de la máquina física, que comparten todos los nodos. Cada fallo se provoca con una orden de `cluster.sh`, que lo anota con su hora en `logs/faults.jsonl`.

### Garantías y dónde se cumplen

Cada garantía tiene su tipo (principio P10): **Corrección** se cumple siempre que se cumplan los supuestos; **Objetivo** es lo que se persigue y se mide; **Límite** es lo que el sistema declara que no hace; **Supuesto** es lo que se da por cierto. La columna «Dónde se cumple» nombra la función y el archivo que la hacen cumplir. Están todas las tablas de garantías de decisions.md, con su sección entre paréntesis, y las de las operaciones de contract.md (§ 3) que no repiten ninguna de ellas, salvo el supuesto de que los procesos de Ray no fallan, que no es de la versión nativa.

#### Replicación y lectura

| N.º | Tipo | Garantía | Dónde se cumple |
|---|---|---|---|
| G1 | Corrección | Con como mucho 2 almacenes caídos, todo objeto confirmado sigue legible y toda escritura puede guardar sus 3 réplicas. («Cuántas copias guardar…») | `Cluster.GetTraced` (`internal/cluster/read.go`) pide a otra réplica y baja por todo el orden de colocación; `Cluster.Put` (`internal/cluster/write.go`) sustituye a cada almacén que falla o vence su plazo por el siguiente del orden hasta tener `confirmed == replicas`. |
| G2 | Límite | Con 3 o más caídos, algunas pistas no se pueden reproducir: el sistema responde `Unavailable` y nunca entrega datos incorrectos. («Cuántas copias guardar…») | `Cluster.GetTraced` devuelve `Unavailable` si no puede afirmar la ausencia; `Session.read` (`internal/playback/session.go`) termina con `Unavailable` tras `DTN_GIVE_UP_SECONDS`; `rpc.Conn.Get` (`internal/rpc/client.go`) rechaza los bytes cuyo hash no es el identificador. |
| G3 | Supuesto | Cada almacén está en su propio nodo, y los nodos no fallan a la vez salvo por un fallo de la máquina física que los aloja. («Cuántas copias guardar…») | Despliegue: `cluster.sh up` crea un contenedor por almacén, con su IP y su volumen. `Store.lock` impide que dos almacenes usen la misma carpeta. |
| G4 | Corrección | Todos los clientes calculan el mismo orden de colocación, y quien lo recorre entero encuentra cualquier réplica confirmada que siga viva. («En qué almacenes se coloca cada réplica») | `placement.Order` (`internal/placement/placement.go`): SHA-256 del nombre lógico y del identificador, sin estado. `GetTraced` no termina con `NotFound` mientras quede algún almacén del orden sin probar (`certain`). |
| G5 | Corrección | Con como mucho S − N almacenes caídos (2), toda escritura guarda sus N réplicas. («En qué almacenes se coloca cada réplica») | `Cluster.Put`: candidatos en el orden de `detector.Prefer`, sustitución con `next`, y un almacén saturado se reintenta en vez de saltarse (`retries`). |
| G6 | Límite | Con más de S − N almacenes caídos, las subidas fallan con `Unavailable`. («En qué almacenes se coloca cada réplica») | `Cluster.Put` devuelve `Unavailable` cuando no quedan candidatos ni peticiones pendientes; `Client.upload` (`internal/client/client.go`) ya lo da antes, sin escribir nada, si la consulta de lápidas no es concluyente. |
| G7 | Límite | Con muchas escrituras pequeñas a la vez y retraso de red, algunas superan su plazo aunque el almacén esté sano. Depende de `DTN_TIMEOUT_MIN_MS`, no de `DTN_MIN_WRITE_MBPS`. No se pierde nada: la réplica se escribe también en el siguiente almacén del orden. («Valores fijados con medidas») | `Cluster.writeTimeout` suma al plazo adaptativo (`Detector.Timeout`, como mínimo `DTN_TIMEOUT_MIN_MS`) el tiempo del tamaño a `DTN_MIN_WRITE_MBPS`; vencido, `Cluster.Put` escribe en el siguiente (`late`, `replace`) y la escritura lenta sigue contando si termina. |
| G8 | Corrección | El audio entregado al decodificador es idéntico byte a byte al guardado, o la reproducción termina con un error. Nunca se entrega un fragmento corrupto ni se salta uno. («Qué hace el reproductor cuando una lectura falla») | `rpc.Conn.Get` comprueba el hash al llegar (`Corrupt`); `Session.feed` entrega los segmentos en orden y espera al siguiente; `Session.finish` comprueba que se entregaron todos los del manifiesto, en orden. |
| G9 | Objetivo | Con como mucho 2 almacenes caídos, la reproducción no tiene cortes, si el retraso de duplicación más una lectura de otra réplica caben en el audio del búfer. («Qué hace el reproductor cuando una lectura falla») | `Cluster.GetTraced` duplica tras `Detector.HedgeDelay` (`internal/detector/detector.go`); `Session.fetch` mantiene pedidos `DTN_BUFFER_SECONDS` por delante. Medido en [E3](../experiments/E3-pares-de-fallos.md): 0 cortes en los 15 pares de fallos. |
| G10 | Límite | Si ninguna réplica de un fragmento responde durante `DTN_GIVE_UP_SECONDS`, la reproducción termina con `Unavailable`. | `Session.read`: reintenta con espera exponencial y variación aleatoria hasta `giveUp`. |
| G11 | Límite | Si un fragmento no existe en ningún almacén, la reproducción termina enseguida con `NotFound`. | `Session.read`, caso `ClassNotFound`. |
| G12 | Semántica | Retirar una pista mientras suena no interrumpe la reproducción: termina normalmente. (contract.md, § 3.3) | Las lápidas solo se consultan antes de empezar, en `Client.openTrack`; la sesión (`internal/playback/session.go`) solo lee segmentos con `GetTraced` y nunca vuelve a mirarlas. |
| G13 | Corrección | El tiempo en pausa nunca cuenta como corte, y pausar no cambia el audio entregado. (contract.md, § 3.3) | `Session.Pause` marca la pausa y guarda el corte en curso (`stallCarry`); mientras dura, `Session.pull` entrega silencio sin avanzar la posición ni abrir cortes, y `Session.feed` sigue entregando los mismos segmentos en el mismo orden. La pausa se ofrece en el panel web; la orden `dtn play` no la tiene. |
| G14 | Límite | Una lectura que ya estaba fallando sigue contando `DTN_GIVE_UP_SECONDS` durante la pausa: la sesión puede terminar con `failed` en pausa. (contract.md, § 3.3) | `Session.read` cuenta su plazo (`giveUp`) con el reloj, sin mirar si la sesión está en pausa. |
| G15 | Corrección | Con como mucho 2 almacenes caídos, nunca se responde `NotFound` para una pista confirmada y no retirada. («Cuándo se responde «no existe» y cuándo «no disponible»») | `Cluster.GetTraced`: `NotFound` solo si se probó todo el orden y los que no dijeron «no lo tengo» son menos de N (`certain`). |
| G16 | Objetivo | Los intentos de un cliente no superan sus primeras peticiones en más de `DTN_RETRY_BUDGET` (0,2) más un mínimo de 10 cada 10 s, salvo los reintentos ya espaciados. («Qué hace un almacén cuando está al máximo de peticiones») | `budget` (`internal/cluster/budget.go`): `sent`, `spent` y `allows`; sin presupuesto, `GetTraced` y `Put` esperan `backoff` en vez de duplicar. |

#### Pertenencia, configuración y comunicación

| N.º | Tipo | Garantía | Dónde se cumple |
|---|---|---|---|
| G17 | Corrección | Ningún proceso lee ni escribe con un S o un N distintos de los de los almacenes que le responden. («Cómo sabe cada cliente qué almacenes existen») | `rpc.Conn.Handshake` (al conectarse, desde `Cluster.handshake` y `checkOthers` en `cmd/dtn-store`); `server.accept` (`internal/rpc/server.go`) comprueba S, N, nombre y protocolo en cada petición; `Store.checkClusterParams` (`internal/store/store.go`) fija S y N en `cluster.json`. |
| G18 | Corrección | Ningún proceso trabaja con un almacén cuyo nombre lógico no es el que el archivo de miembros da a esa dirección. | `identity.Credentials.Client` (`internal/identity/identity.go`) exige el certificado `store/NOMBRE` al abrir la conexión; `Handshake` compara el nombre que responde. |
| G19 | Corrección | Ningún proceso arranca con un archivo de miembros que no liste exactamente S almacenes. | `config.Cluster.CheckMembers` (`internal/config/config.go`), llamado por `execute` (`cmd/dtn`) y `run` (`cmd/dtn-store`); `members.Validate` rechaza nombres o direcciones repetidos y direcciones que no son IP. |
| G20 | Límite | Un almacén que no responde al conectarse no se comprueba. | `Cluster.handshake` lo deja sospechoso y sigue; lo cubre `server.accept`, que vuelve a comprobarlo en cada petición. |
| G21 | Límite | Cambiar S o N exige empezar con la carpeta de datos vacía. Cambiar la dirección de un nodo exige cambiar el archivo de miembros. | `Store.checkClusterParams` rechaza arrancar con otros valores; `members.Load` lee las direcciones una vez, al arrancar. |
| G22 | Supuesto | El conjunto de almacenes no cambia mientras el sistema funciona. | No hay operación que lo cambie: cada proceso lee `deploy/members.json` al arrancar (`members.Load`). |
| G23 | Corrección | Ninguna petición se repite ni se dirige a otro almacén sin que lo decida el código del sistema. («Cómo se comunican los procesos») | `rpc.Dial` (`internal/rpc/client.go`): una conexión `passthrough` por almacén, con `WithDisableRetry`, `WithDisableServiceConfig` y `WithNoProxy`. Queda el reenvío de gRPC de una petición que ningún almacén empezó a procesar. |
| G24 | Límite | Un plazo vencido no dice si la petición tuvo efecto: una escritura con error tiene resultado incierto. | `client.operation` pone su `op_id` al error, y lo que no es un error del contrato lo convierte en `Unavailable`; `report` (`cmd/dtn`) añade «uncertain outcome: repeating is safe» en `upload` y `withdraw`. |

#### Metadatos, subida y búsqueda

| N.º | Tipo | Garantía | Dónde se cumple |
|---|---|---|---|
| G25 | Corrección | Con como mucho 2 almacenes caídos, la búsqueda devuelve todas las pistas confirmadas y no retiradas. («Dónde viven los metadatos de cada pista») | `scatter` (`internal/cluster/scatter.go`) pregunta a los 5; `Store.Search` filtra con `objects.Matches`; `Client.search` une, quita repetidos y marca `Complete` si `len(unreachable) < N`. |
| G26 | Supuesto | Los metadatos no se editan. («Dónde viven los metadatos de cada pista») | No existe la operación: `parse` (`cmd/dtn`) solo admite `upload`, `search`, `list`, `play`, `withdraw` y `panel`, y el panel ofrece las mismas operaciones. Un objeto no se puede cambiar: `Store.PutFrom` solo guarda bytes cuyo hash es su identificador. |
| G27 | Corrección | El mismo contenido de un manifiesto o una lápida produce siempre el mismo identificador, lo escriba quien lo escriba y con la implementación que sea. («Cómo se escriben los manifiestos y las lápidas») | `canon.Encode` (`internal/canon/canon.go`), `objects.EncodeManifest` y `EncodeTombstone`; `objects.DecodeObject` solo reconoce los bytes que esas funciones producen. Comprobado contra vectores del prototipo (`internal/testvectors`). |
| G28 | Corrección | El mismo título, artista o motivo con otra composición Unicode o con espacios en los extremos produce el mismo identificador. («Cómo se normalizan los textos de una pista») | `objects.NormalizeText` (NFC y sin espacios en los extremos), aplicada por `ValidateText` y `ValidateMetadata` antes de construir el manifiesto o la lápida. |
| G29 | Corrección | El resultado de una búsqueda no depende del orden en que respondan los almacenes. («Cómo se busca una pista») | `Client.search`: une en mapas y ordena por artista, título e identificador. |
| G30 | Límite | Si `complete = false`, puede faltar alguna pista confirmada y puede aparecer alguna retirada. El resultado lo indica. (contract.md, § 3.2) | `Client.search` devuelve lo que llegó dentro del plazo de `scatter`, con `Complete = false` y la lista `Unreachable`. |
| G31 | Límite | Una pista visible que aún no está confirmada puede aparecer o faltar, también con `complete = true`. (contract.md, § 3.2) | `Store.Search` devuelve todo manifiesto que el almacén guarda, desde que `Store.PutFrom` lo indexa, sin saber si ya tiene sus N réplicas. |
| G32 | Supuesto | Cada manifiesto y cada lápida tienen sus N réplicas: las perdidas se reponen antes de que un objeto acumule N pérdidas. (contract.md, § 3.2) | La regla de `Complete` en `Client.search` cuenta con ello; lo mantiene la reparación (`repair.plan`, `Repairer.restore`; G54). |
| G33 | Corrección | Toda pista visible tiene todos sus fragmentos guardados con todas sus réplicas. («Cuándo se considera completa una subida») | `Client.upload`: paso 6, `putAll` escribe segmentos, segmento inicial y original, y se detiene al primer fallo; paso 7, el manifiesto, solo después. |
| G34 | Corrección | Si `upload` devuelve un identificador, la pista está confirmada y todos sus objetos tienen N réplicas. (contract.md, § 3.1) | `Client.upload` solo devuelve el identificador si `putAll` y después `Cluster.Put` del manifiesto terminan sin error, y `Cluster.Put` solo termina sin error con `confirmed == replicas`. |
| G35 | Límite | Una pista puede ser visible sin estar confirmada: mientras se escribe su manifiesto, o tras una subida fallida, hasta que se repite o la reparación completa sus réplicas. | `Cluster.Put` del manifiesto puede terminar con `Unavailable` con 1 o 2 réplicas escritas; lo completan repetir la subida (`Store.PutFrom` responde `existing`) o `repair.plan`. |
| G36 | Semántica | Un error al subir significa resultado incierto. Repetir la subida es seguro y la completa. | Los identificadores son el hash del contenido (`ids.Of`); `Store.PutFrom` es idempotente y renueva la antigüedad (`renewIfValid`). |
| G37 | Supuesto | Todos los clientes usan la misma versión de `ffmpeg` con los mismos argumentos. («Cómo se garantiza que repetir una subida produzca lo mismo») | `media.Tools.Encode` (`internal/media/media.go`) fija los argumentos y pide salida exacta (`+bitexact`); `client.New` registra la versión (`encoder`) en cada subida. No se comprueba entre clientes. |
| G38 | Corrección | Todo segmento de audio confirmado se puede decodificar junto con el segmento inicial de su pista. («Cómo se divide el audio en fragmentos») | Lo produce `media.Tools.Encode`: ffmpeg empaqueta Opus en fMP4 con su segmento inicial y la subida termina con `Invalid` si ffmpeg falla. La comprobación de cada segmento con el inicial que describe esa sección no está en el código; en la reproducción, `Session.decode` termina con `failed` si el decodificador no acepta un segmento. |
| G39 | Supuesto | Lo que se reproduce es la versión recodificada. El original se conserva aparte. | `Client.upload` guarda el original como un objeto más (`snapshot`), y `MakeManifest` lo apunta en `original`; la reproducción solo pide `init` y `segments`. |

#### Retirada

| N.º | Tipo | Garantía | Dónde se cumple |
|---|---|---|---|
| G40 | Corrección | Con como mucho 2 almacenes caídos, una pista cuya retirada se confirmó no aparece en ninguna búsqueda completa posterior; si se retiró la grabación, tampoco otra con el mismo original. («Cómo se retira una pista») | `Cluster.PutEverywhere` confirma la lápida con N copias; `Store.Search` devuelve todas sus lápidas; `Client.search` descarta las pistas retiradas y las de originales retirados. |
| G41 | Corrección | Retirar solo una pista no retira ninguna otra. | `objects.Tombstone.Withdraws`: una lápida sin `original` (`TrackOnly`) solo coincide con su `track_id`. |
| G42 | Objetivo | Tras la reparación, cada lápida está en todos los almacenes, y basta con que responda uno para ver la retirada. | `repair.plan` (`internal/repair/plan.go`): para una lápida, los destinos son todos los que no la tienen; las lápidas nunca se recortan ni se limpian. |
| G43 | Límite | El original se reconoce por su hash: recodificar o modificar el archivo esquiva la retirada. La retirada de solo la pista no protege una licencia. | `Tombstone.Withdraws` compara el hash del original, no el audio. |
| G44 | Supuesto | Una retirada no se deshace. | No existe petición que borre: la tabla `callers` (`internal/rpc/access.go`) no tiene ninguna, y `repair.plan` no propone borrar lápidas. |
| G45 | Corrección | Con como mucho 2 almacenes caídos, una subida nunca confirma una pista retirada, ni una cuya grabación se retiró, si la retirada se confirmó antes de empezar la subida. («Qué pasa al volver a subir una pista retirada») | `Client.upload`, paso 5: `tombstones(track_id, original)` antes de escribir nada; `Conflict` si hay lápida y `Unavailable` si no es concluyente. |
| G46 | Corrección | Un cliente sin el papel `curator` no puede retirar ninguna pista. («Quién puede retirar una pista») | `rpc.MayPut`: solo `curator` y `store` escriben lápidas. Lo aplica `server.Put` con la clase del objeto, que el almacén conoce al comprobar sus bytes en `Store.PutFrom`, antes de darle su nombre. `execute` (`cmd/dtn`) lo comprueba también antes de empezar. |
| G47 | Corrección | Con como mucho 2 almacenes caídos, el cliente nunca toma por vigente una pista cuya retirada se confirmó. («Cómo encuentra el cliente la lápida de una pista») | `Client.openTrack` consulta `Client.tombstones` antes de reproducir; la consulta es concluyente si `len(unreachable) < N`. |
| G48 | Límite | Con 3 o más almacenes caídos, `play` puede reproducir una pista retirada, y lo indica. | `Client.OpenPlayback` pasa `WithdrawalChecked: conclusive`, y `Session.beginOutput` lo emite en `started`. |
| G49 | Límite | Un almacén que tarda más de `DTN_SEARCH_TIMEOUT_MS` en responder cuenta como no respondido. Con 3 o más así, por carga y no por caída, `upload` responde `Unavailable` y `play` lo indica, igual que si estuvieran caídos. | `Client.tombstones` limita la consulta a `SearchTimeout`; `Client.Search` usa el mismo plazo para toda la búsqueda. |

#### Almacén

| N.º | Tipo | Garantía | Dónde se cumple |
|---|---|---|---|
| G50 | Corrección | Toda escritura confirmada por un almacén sobrevive a la caída y el reinicio de su proceso. («Cómo guarda un almacén sus objetos») | `writeAtomically` (`internal/store/store.go`): archivo temporal, `fsync`, renombrado y `fsync` del directorio antes de que `Store.PutFrom` responda; `Store.recover` reconstruye el índice al arrancar, antes de que `cmd/dtn-store` empiece a escuchar. |
| G51 | Supuesto | El disco respeta `fsync`. Todos los volúmenes están en el mismo disco físico. | Despliegue: `cluster.sh` crea un volumen Docker por nodo en la misma máquina. |
| G52 | Corrección | Un almacén nunca entrega un objeto cuyo hash no coincida con su identificador. («Cómo se detecta la corrupción») | `Store.GetTo` comprueba el hash entero antes de enviar el primer byte y aparta la copia a cuarentena (`Corrupt`); `Store.PutFrom` rechaza lo que no coincide (`Invalid`); `Store.Scrub` lo recorre todo cada `DTN_SCRUB_INTERVAL_SECONDS`; `renewIfValid` no confirma una copia dañada. |
| G53 | Corrección | Un almacén nunca tiene más de `DTN_STORE_CONCURRENCY` peticiones en curso, ni más de `DTN_BACKGROUND_CONCURRENCY` de trabajo de fondo. («Qué hace un almacén cuando está al máximo de peticiones») | `Store.admit`: rechaza en el acto con `Unavailable` de saturación. `Ping` y `Stats` no pasan por él, a propósito. |

#### Reparación y limpieza

| N.º | Tipo | Garantía | Dónde se cumple |
|---|---|---|---|
| G54 | Objetivo | Tras perderse un almacén, cada objeto vuelve a tener N réplicas en como mucho `DTN_STORE_LOST_SECONDS` más dos periodos de reparación, si quedan almacenes vivos suficientes. («Cómo se recupera la redundancia perdida») | `Repairer.probed` (`internal/repair/repair.go`) da al almacén por perdido y pide una ronda (`notice`); `presumption` deja de contar su inventario; `plan` elige destinos; `Repairer.restore` copia. Medido en [E3](../experiments/E3-pares-de-fallos.md): 3 copias de nuevo en 0,3–12,6 s con plazos cortos. |
| G55 | Objetivo | Con dos componentes caídos cualesquiera, quedan almacenes vivos que reparan. | `cmd/dtn-store` arranca `Repairer.Run` dentro de cada almacén; cada uno decide con su propia vista y solo repara aquello de lo que es responsable (`plan`). |
| G56 | Límite | Mientras un almacén calla sin darse por perdido, los objetos que guarda tienen una réplica menos. | `Repairer.presumption`: siguen contando las réplicas de su último inventario. |
| G57 | Límite | Mientras algún almacén no responde, no se recortan copias de más ni se borra nada. | `repair.plan`: ambas cosas exigen `complete`, que respondieran todos. |
| G58 | Límite | Un objeto escrito en un sustituto se queda ahí cuando vuelve el almacén que le tocaba. | `repair.plan`: solo repone si hay menos de N réplicas, y solo recorta si los N primeros del orden ya lo tienen. |
| G59 | Límite | Si quien repara se reinicia, vuelve a contar desde cero el tiempo que lleva callado cada almacén. | `Repairer.peers` (`silentSince`) vive en memoria. |
| G60 | Corrección | Un objeto referenciado por una pista vigente nunca se borra. («Qué se hace con los objetos que nadie usa») | `repair.inUse` marca segmentos, segmento inicial y original de todo manifiesto no retirado; `plan` solo propone borrar datos sin marcar, y solo con todos respondiendo. |
| G61 | Corrección | Un objeto escrito hace menos de `DTN_GC_GRACE_SECONDS` nunca se borra, aunque el almacén se reinicie o cambie la hora del sistema. («Cómo borra un almacén un objeto sin uso») | `Store.DeleteIfOlder`: comprueba la antigüedad y borra bajo el mismo cerrojo; la antigüedad usa la lectura monótona de `time.Now`, y `Store.recover` la pone a 0 al arrancar. |
| G62 | Supuesto | Toda subida termina antes de `DTN_GC_GRACE_SECONDS`. | `client.operation` corta la subida a `DTN_UPLOAD_TIMEOUT_SECONDS`; se cumple mientras se cumpla G65. |
| G63 | Límite | Un almacén que se reinicia más a menudo que `DTN_GC_GRACE_SECONDS` no borra nada. | `Store.recover` pone a 0 la antigüedad de todo. |

#### Plazos, partición y seguridad

| N.º | Tipo | Garantía | Dónde se cumple |
|---|---|---|---|
| G64 | Objetivo | Toda operación termina en como mucho su plazo total. («Cuánto puede durar una operación») | `client.operation` da a cada una su plazo (`UploadTimeout`, `SearchTimeout`, `WithdrawTimeout`); en `play`, `Session.read` limita cada fragmento a `DTN_GIVE_UP_SECONDS`. |
| G65 | Supuesto | `DTN_UPLOAD_TIMEOUT_SECONDS` es mucho menor que `DTN_GC_GRACE_SECONDS`. («Cuánto puede durar una operación») | Valores por defecto: 600 frente a 86 400 (`config.LoadClient` y `config.LoadStore`). No se comprueba entre procesos: el cliente y el almacén se configuran por separado. |
| G66 | Corrección | Durante una partición, ninguna subida ni retirada se confirma en un lado con menos de N almacenes alcanzables. («Qué pasa durante una partición») | `Cluster.Put` y `Cluster.PutEverywhere` solo confirman con N respuestas; la subida no escribe sin una consulta de lápidas concluyente. |
| G67 | Corrección | Ningún lado entrega nunca datos distintos de los subidos. | Las comprobaciones de hash de G8 y G52. |
| G68 | Límite | En un lado con menos de N almacenes se puede reproducir una pista retirada en el otro lado, y la sesión lo indica. | Como G48. |
| G69 | Límite | Una retirada que respondió `Unavailable` en el lado pequeño puede acabar aplicada al sanar. | `Cluster.PutEverywhere` deja la lápida en los almacenes que alcanza; `repair.plan` la copia a todos. |
| G70 | Objetivo | Tras sanar, las lápidas llegan a todos los almacenes y cada objeto vuelve a N réplicas en el tiempo de reconciliación, que se mide. | El `keepalive` de `internal/rpc/rpc.go` descubre en 10 s las conexiones muertas; `Repairer.probed` ve volver a los almacenes y pide una ronda. Medido: 1,4–3,7 s con plazos cortos («Qué pasa durante una partición»). |
| G71 | Corrección | Una petición de un cliente sin el papel necesario nunca tiene efecto en ningún almacén. («Quién puede hacer qué») | `server.accept` comprueba el papel contra `callers` antes de toda operación; en `put`, `MayPut` se aplica dentro de `Store.PutFrom` antes del renombrado. Una conexión sin certificado válido no llega a ninguna operación (`Credentials.Server`: `RequireAndVerifyClientCert`). |
| G72 | Corrección | Ningún proceso sin certificado de `store` recibe réplicas ni inventarios. | `callers`: `survey` e `inventory` solo para `store`; `Repairer.copy` envía por conexiones abiertas con `Credentials.Client`, que exige `store/NOMBRE`. |
| G73 | Límite | No hay revocación: un certificado robado vale hasta que se vuelven a crear la autoridad y todos los certificados. | `identity.Authority.Issue` emite certificados de un año (`validity`); no hay lista de revocación. |
| G74 | Límite | No hay cuotas: un `uploader` puede llenar los discos dentro de los límites de cada subida. | Solo `DTN_MAX_UPLOAD_BYTES` y `DTN_MAX_UPLOAD_SECONDS` (`Client.snapshot`, `media.Tools.Check`). |
| G75 | Supuesto | Un almacén autenticado no miente, y la clave de la autoridad no sale de la máquina anfitriona. | Fuera del código: `cluster.sh` guarda la clave en `deploy/certs` y entrega a cada nodo solo la suya. |

#### Panel web

| N.º | Tipo | Garantía | Dónde se cumple |
|---|---|---|---|
| G76 | Corrección | La página muestra los mismos eventos que `dtn play --json`, en el mismo orden. («Cómo se usa el sistema desde un navegador») | `Panel.playback` (`internal/panel/panel.go`) devuelve los de `Session.Events`. |
| G77 | Corrección | Detener una reproducción desde el panel libera el decodificador y la salida de audio, y deja el resumen. («Cómo se usa el sistema desde un navegador») | `Panel.stop` llama a `Session.Stop` y espera a que termine. |
| G78 | Supuesto | Quien tiene acceso a la propia máquina es de confianza: el panel no tiene usuarios ni contraseñas. («Cómo se usa el sistema desde un navegador») | `Panel.Serve` escucha solo en `127.0.0.1`, y `Panel.Handler` rechaza lo que venga de otra máquina o de otra página web. |
| G79 | Límite | Una sola reproducción a la vez por panel. («Cómo se usa el sistema desde un navegador») | `Panel.play` detiene la que suena o se está abriendo antes de abrir otra. |

### Valores que usan las garantías

| Variable | Valor | Para qué |
|---|---|---|
| `DTN_BUFFER_SECONDS` / `DTN_PREROLL_SECONDS` | 16 / 4 | Audio pedido por delante y audio necesario para empezar a sonar (G9). |
| `DTN_HEDGE_MIN_MS` | 20 | Mínimo del retraso de duplicación (G9). |
| `DTN_TIMEOUT_MIN_MS` / `DTN_TIMEOUT_MAX_MS` | 200 / 2000 | Límites del plazo de sospecha (G7, G9, G15). |
| `DTN_RETRY_BUDGET` | 0,2 | Presupuesto de reintentos y duplicaciones (G16). |
| `DTN_MIN_WRITE_MBPS` | 2,5 | Caudal de disco que da el plazo de cada escritura y de cada copia de la reparación según su tamaño (G5, G7, G54). El prototipo sigue en 10. |
| `DTN_GIVE_UP_SECONDS` | 30 | Tiempo sin conseguir un fragmento antes de `Unavailable` (G10). |
| `DTN_SEARCH_TIMEOUT_MS` | 2000 | Plazo de la búsqueda y de la consulta de lápidas (G49). |
| `DTN_STORE_LOST_SECONDS` / `DTN_REPAIR_INTERVAL_SECONDS` | 60 / 30 | Cuándo se da un almacén por perdido y cada cuánto se repara (G54). |
| `DTN_GC_GRACE_SECONDS` / `DTN_UPLOAD_TIMEOUT_SECONDS` | 86 400 / 600 | Periodo de gracia de la limpieza y plazo de una subida (G61, G62). |

`DTN_STORE_LOST_SECONDS`, `DTN_MIN_WRITE_MBPS`, `DTN_HEDGE_MIN_MS` y `DTN_RETRY_BUDGET` se fijaron con medidas en los cinco nodos (experimento [E5](../experiments/E5-ajuste-de-plazos.md); decisions.md, «Valores fijados con medidas»). Los demás son el punto de partida de «Parámetros».

---

## 2. Arquitectura sin Ray

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../architecture-native-dark.png">
  <img alt="Diagrama de la versión nativa: en una máquina anfitriona, a la izquierda los clientes (orden dtn con ffmpeg y administración) y las herramientas del operador (cluster.sh, dtn-certs, Docker y dtn-faults); a la derecha, dentro de la red dtn-net, cinco nodos, cada uno con su supervisor dtn-node, su almacén dtn-store y su disco. Los clientes abren una conexión con cada almacén, los almacenes forman una malla entre sí, y dos líneas discontinuas marcan los límites de confianza." src="../architecture-native-light.png">
</picture>

El diagrama, cómo leerlo y cómo se observó cada proceso y cada conexión con el sistema en marcha están en [architecture-native.md](../architecture-native.md). Aquí se resume.

### Nodos y procesos

Un **nodo** es un contenedor con su red, su IP fija en `dtn-net` (`10.77.0.11` a `10.77.0.15`) y su volumen de datos. Hay cinco, y no hay ningún proceso central: ni registro, ni coordinador, ni agente de reparación único.

| Proceso | Dónde | Cuántos | Código | Qué hace |
|---|---|---|---|---|
| Supervisor (`dtn-node`) | Cada nodo, PID 1 | 5 | `cmd/dtn-node` | Arranca el almacén, espera a que termine y lo relanza con espera creciente. |
| Almacén (`dtn-store`) | Cada nodo, hijo del supervisor, `:7400` | 5 | `cmd/dtn-store`, `internal/store`, `internal/rpc`, `internal/repair` | Guarda objetos en su disco, comprueba hashes y papeles, repara y limpia sus copias. |
| Orden `dtn` | Máquina anfitriona | Uno por orden | `cmd/dtn`, `internal/client`, `internal/cluster`, `internal/detector`, `internal/playback` | Sube, busca, reproduce y retira; decide a qué almacenes pedir cada cosa. `dtn panel` además sirve una página en `127.0.0.1` (3.9). |
| `ffmpeg` / `ffprobe` | Máquina anfitriona, hijos de `dtn` | Los que lanza cada subida o reproducción | `internal/media`, `internal/playback` | Comprueba y recodifica al subir; decodifica al reproducir. |
| Administración (`dtn-admin`) | Contenedor de usar y tirar en `dtn-net` | Uno por orden | `cmd/dtn-admin` | `status`, `stats` y `trace`. |
| `cluster.sh`, `dtn-certs`, Docker, `dtn-faults` | Máquina anfitriona | — | `deploy/cluster.sh`, `cmd/dtn-certs`, `deploy/Dockerfile` | Herramientas del operador: crear nodos y certificados, provocar fallos, reunir registros. |

### Caminos de comunicación

Todas las conexiones de red entre procesos del sistema son gRPC sobre TLS mutuo (`internal/rpc`, `internal/identity`). Las demás filas son entre un proceso y sus hijos, o acciones del operador.

| De | A | Qué viaja |
|---|---|---|
| `dtn` | Los 5 almacenes | Una conexión por almacén, desde el principio de la orden: saludo (`ping`), `put`, `get`, `search` y `tombstones`. |
| `dtn-admin` | Los 5 almacenes | `ping` y `stats`. |
| Almacén | Los otros 4 | Una conexión persistente con cada uno: `ping` de los sondeos, `survey` en cada ronda de reparación y `put` al reponer una réplica. Al arrancar, una conexión breve para comprobar nombre, S y N. |
| Supervisor | Almacén | Proceso padre e hijo: arranque, espera y relanzamiento. |
| `dtn` | `ffmpeg` | Al subir, archivos en una carpeta temporal; al reproducir, tuberías. |
| Navegador de la misma máquina | `dtn panel` | HTTP en `127.0.0.1`: la página, las órdenes, el estado de los almacenes y los eventos de la reproducción (G78). |
| `cluster.sh`, `dtn-faults` | Contenedores y su red | Fuera del sistema: `docker kill`/`start`, señales al almacén, `tc netem` y `nft`. |

Todos los procesos leen el mismo archivo de miembros, `deploy/members.json`, con la dirección de cada almacén.

### Límites de confianza

Hay tres zonas (detalle en architecture-native.md, «Límites de confianza»): la **máquina anfitriona**, donde el operador lo controla todo; la **zona de los almacenes**, procesos con certificado `store` que pueden caer pero no mentir; y los **clientes**, que solo pueden lo que su papel permite. Toda conexión que entra en la zona de los almacenes lleva TLS mutuo, y el almacén comprueba el papel en cada petición (G71, G72).

### Qué cae junto

- **El almacén:** solo su proceso. El supervisor lo relanza en 0,1 s con una encarnación nueva, y su índice se reconstruye desde el disco.
- **El supervisor o el nodo:** el nodo entero. Nadie lo relanza dentro del sistema; pasados `DTN_STORE_LOST_SECONDS`, los demás reponen sus réplicas.
- **Un cliente:** solo lo que hacía. Una subida a medias no deja nada visible.
- **La máquina anfitriona:** todo. Es el fallo correlacionado que el modelo de fallos no tolera.

---

## 3. Componentes

Cada perfil sigue el mismo orden: responsabilidad, dónde corre, entradas y salidas, estado propio, dependencias y protocolo; después, cómo decide, por qué es así y qué pasa cuando falla él o algo de lo que depende.

### 3.1 Almacén (`dtn-store`)

| | |
|---|---|
| **Responsabilidad** | Guardar objetos inmutables de forma durable, entregarlos comprobados, responder búsquedas sobre sus manifiestos y lápidas, y limitar su propia carga. |
| **Dónde corre** | Un proceso por nodo, hijo del supervisor, en `:7400`. |
| **Entradas y salidas** | Entran `put`, `get`, `search`, `tombstones`, `survey`, `inventory`, `ping` y `stats` (contract.md, § 7). Sale el objeto, el resultado o un error con su clase. |
| **Estado propio** | En disco: `objects/` (un archivo por objeto, con su SHA-256 por nombre), `quarantine/`, `tmp/`, `LOCK`, `incarnation` y `cluster.json` (S y N). En memoria: el índice de objetos con su tamaño y antigüedad, los manifiestos, las lápidas por `track_id` y por `original`, y los contadores de `stats`. |
| **Depende de** | Su disco, su certificado y el archivo de miembros. |
| **Protocolo** | Servidor gRPC con TLS mutuo (`rpc.NewServer`). Cada petición lleva `op_id`, intento, prioridad y el nombre, S, N y versión que espera quien la envía. |

**Cómo decide.** `server.accept` rechaza sin efecto lo que no viene con certificado, con un papel que no lo permite, sin plazo o para otro almacén, S o N. `Store.admit` admite una petición si hay sitio, en total y de fondo, y si no la rechaza en el acto por saturación. `Store.PutFrom` escribe a un temporal mientras llega, comprueba el hash y la clase del objeto, pregunta a `MayPut` y solo entonces le da su nombre. `Store.GetTo` comprueba el hash entero antes de enviar.

**Por qué así.** Un archivo por objeto con escritura atómica hace que «confirmado» signifique «sobrevive a un reinicio» sin base de datos («Cómo guarda un almacén sus objetos»). Rechazar en el acto deja al cliente pedir a otra réplica en vez de esperar en una cola («Qué hace un almacén cuando está al máximo de peticiones»).

**Si falla él.** Si cae, el supervisor lo relanza; `Store.Open` toma el bloqueo de la carpeta, incrementa la encarnación y reconstruye el índice, y solo después escucha. Lo escrito mientras estuvo caído lo repone la reparación. Si se cuelga, el supervisor no lo ve: los clientes lo evitan por sus plazos y los demás almacenes lo dan por perdido pasado `DTN_STORE_LOST_SECONDS`.

**Si falla aquello de lo que depende.** Una copia dañada en disco se aparta a cuarentena al leerla o en la comprobación periódica, y desaparece de su inventario, así que la reparación la repone. Si la carpeta ya está bloqueada por otro proceso, o se creó con otro S o N, no arranca, y el supervisor lo vuelve a intentar con espera creciente. Con un error de configuración (un valor mal escrito, un certificado que falta o no es suyo, o un S o un N distintos de los de otro almacén) termina con código 2, y el supervisor deja de intentarlo.

### 3.2 Reparación (`internal/repair`, dentro de cada almacén)

| | |
|---|---|
| **Responsabilidad** | Devolver cada objeto a N réplicas, llevar cada lápida a todos los almacenes, borrar las copias propias que nadie usa y recortar las copias de más. |
| **Dónde corre** | Dentro de cada uno de los cinco procesos `dtn-store`, como trabajo de fondo. |
| **Entradas y salidas** | Entran las respuestas a `ping` (sondeos cada `DTN_PROBE_INTERVAL_SECONDS`) y a `survey` (inventario, manifiestos y lápidas de cada almacén). Salen `put` hacia otros almacenes y borrados de sus propias copias. |
| **Estado propio** | En memoria, por cada otro almacén: su última encarnación, desde cuándo calla, si está perdido y su último inventario. Nada en disco. |
| **Depende de** | Su almacén local y las conexiones con los otros cuatro. |
| **Protocolo** | Cliente gRPC con certificado `store`, con prioridad de fondo. |

**Cómo decide.** `Repairer.probed` anota cuándo calla, vuelve o se reinicia cada almacén, y lo da por perdido tras `DTN_STORE_LOST_SECONDS`; cada uno de esos cambios pide una ronda, además de la periódica. En cada ronda, `repair.plan` mira solo los objetos que guarda: repara aquellos en los que es el primer almacén del orden de colocación entre los que tienen copia, cuenta como réplicas las de un almacén que calla sin estar perdido, y borra o recorta solo sus propias copias y solo si respondieron todos. Repone primero lo que tiene menos réplicas.

**Por qué así.** No necesita elegir responsable: copiar un objeto inmutable dos veces no hace daño, así que basta con que cada almacén decida con su vista («Cómo se recupera la redundancia perdida»). El plazo de pérdida evita copiar todo lo que guarda un almacén que solo se reinició.

**Si falla él.** Cae con su almacén, y los demás siguen reparando. Al volver, empieza sin saber cuánto lleva callado cada uno (G59).

**Si falla aquello de lo que depende.** Un almacén colgado solo se deja fuera a sí mismo, porque `survey` es una sola petición con plazo. Uno saturado se reintenta con espera (`patiently`). Una copia que falla se reintenta en la ronda siguiente.

### 3.3 Supervisor (`dtn-node`)

| | |
|---|---|
| **Responsabilidad** | Mantener en marcha el almacén de su nodo. |
| **Dónde corre** | PID 1 de cada contenedor. |
| **Entradas y salidas** | Entra la terminación del almacén y las señales del contenedor; sale el arranque del almacén y una línea de registro por arranque y por caída con su causa. |
| **Estado propio** | Solo la espera actual entre relanzamientos. |
| **Depende de** | El ejecutable `dtn-store` de la imagen. |
| **Protocolo** | Proceso padre e hijo. |

**Cómo decide.** `supervise` espera de `DTN_RESTART_FIRST_MS` a `DTN_RESTART_MAX_MS`, duplicando, y vuelve al mínimo si el almacén aguantó `DTN_RESTART_MAX_MS`. Si el almacén termina con código 2 (configuración), no lo relanza y termina también.

**Por qué así.** La decisión de relanzar queda dentro del sistema y se registra, en vez de en la política de Docker («Qué pasa cuando un almacén cae y vuelve»).

**Si falla él.** Muere el contenedor, y con él el almacén (`Pdeathsig`): es la caída de nodo, ya cubierta.

**Si falla aquello de lo que depende.** Un almacén que cae en bucle se relanza cada vez más despacio; uno colgado no se relanza.

### 3.4 Orden `dtn` y biblioteca del cliente (`cmd/dtn`, `internal/client`)

| | |
|---|---|
| **Responsabilidad** | Las cuatro operaciones del contrato, con su orden de escritura, su comprobación de lápidas y su forma de responder. |
| **Dónde corre** | Un proceso por orden, fuera de los nodos. |
| **Entradas y salidas** | Entran los argumentos, la configuración `DTN_*`, el certificado y el archivo de miembros. Sale el resultado (texto o `--json`), el código de salida, el registro (`DTN_LOG_FILE`) y la historia (`DTN_HISTORY_FILE`). |
| **Estado propio** | El `op_id` de cada operación; una copia privada del archivo al subir. Nada compartido con otros clientes. |
| **Depende de** | La capa de replicación (3.5), `ffmpeg` y `ffprobe`, y el motor de reproducción (3.6). |
| **Protocolo** | Llama a la capa de replicación; hacia fuera, la línea de órdenes (decisions.md, «Cómo se usa el sistema desde fuera»). |

**Cómo decide.** `Client.upload` valida, copia, recodifica, construye el manifiesto (y con él el identificador), consulta las lápidas, escribe todo menos el manifiesto y por último el manifiesto. `Client.search` une las respuestas, aplica las retiradas y ordena. `Client.withdraw` no escribe otra lápida si una existente ya cubre lo pedido (`Tombstone.Covers`). `client.operation` da a cada operación su plazo, su `op_id` y sus dos líneas de historia.

**Por qué así.** El manifiesto al final y los identificadores por hash dan una subida que se puede repetir sin coordinación («Cuándo se considera completa una subida»).

**Si falla él.** Cae solo esa orden. Una subida a medias deja objetos sin manifiesto, que nadie ve y que la limpieza borra pasado el periodo de gracia.

**Si falla aquello de lo que depende.** Sin ningún almacén, `Unavailable` sin `op_id` (salvo `search` y `list`, que responden vacío e incompleto). Si `ffmpeg` no puede leer el archivo, `Invalid`. Si no puede escribir el registro, avisa y sigue.

### 3.5 Replicación en el cliente (`internal/cluster`, `internal/detector`)

| | |
|---|---|
| **Responsabilidad** | Decidir a qué almacenes pedir cada cosa: escribir en 3, leer de 1 con cambio de fuente, preguntar a los 5 al buscar. Sospechar de los almacenes que fallan y readmitirlos. |
| **Dónde corre** | Dentro de cada proceso `dtn` (y su `Cluster` equivalente en el prototipo, `RayCluster`). |
| **Entradas y salidas** | Entran objetos, identificadores y consultas; salen objetos con la traza de qué almacén los entregó (`ReadTrace`) o un error de clase `NotFound` o `Unavailable`. |
| **Estado propio** | En memoria, por almacén: la conexión, SRTT y RTTVAR, si es sospechoso, las peticiones en curso y el objeto con que se le sondeará. El presupuesto de reintentos de los últimos 10 s. |
| **Depende de** | Las conexiones gRPC con los cinco almacenes y el archivo de miembros. |
| **Protocolo** | Cliente gRPC (`rpc.Conn`): una petición por llamada, siempre con plazo. |

**Cómo decide.** Para leer (`GetTraced`), las candidatas son los 3 primeros almacenes no sospechosos del orden; pide a la que tiene menos peticiones en curso, duplica a la siguiente si no responde tras el retraso de duplicación, y si falla sigue bajando. La petición que pierde se deja hasta su plazo de sospecha (`linger`), para que un almacén colgado llegue a sospechoso. Para escribir (`Put`), envía a los 3 primeros no sospechosos y sustituye al que falla o vence su plazo, que crece con el tamaño a `DTN_MIN_WRITE_MBPS`; a uno saturado lo reintenta. Las lápidas van a todos (`PutEverywhere`). El detector (`Detector.Observe`, `Timeout`, `HedgeDelay`) sigue a Jacobson y Karels.

**Por qué así.** Las peticiones duplicadas diferidas dan casi todo el beneficio de pedir a dos réplicas con muy poca carga extra, y la réplica menos ocupada reparte una pista muy escuchada («De qué réplica se lee»). Sospechar es local y reversible; no mueve datos («Cómo se detecta que un almacén falla»).

**Si falla él.** Cae con su proceso `dtn`. No deja estado en ningún sitio.

**Si falla aquello de lo que depende.** Un almacén que rechaza la conexión, la corta o vence su plazo pasa a sospechoso y se sondea cada `DTN_TIMEOUT_MAX_MS`, con una lectura del objeto que no entregó o, si no había ninguno, con `ping`; vuelve cuando responde. Si se agota el presupuesto, deja de duplicar pero nunca de probar las demás réplicas.

### 3.6 Reproducción (`internal/playback`, con `ffmpeg`)

| | |
|---|---|
| **Responsabilidad** | Reproducir una pista con su propio reloj, medir cada corte y nunca entregar un segmento incorrecto ni saltarse uno. |
| **Dónde corre** | Dentro del proceso `dtn play`, con un `ffmpeg` hijo como decodificador. |
| **Entradas y salidas** | Entran el manifiesto y los segmentos que lee la capa de replicación; salen los eventos y el resumen. |
| **Estado propio** | La ventana de segmentos pedidos y recibidos, el PCM decodificado, la posición y los contadores de cortes y cambios de fuente. |
| **Depende de** | La capa de replicación, `ffmpeg` y una salida (`playback.Output`). Con `--headless`, `playback.Headless`: el reloj de una tarjeta de sonido, que cada 20 ms pide 20 ms de muestras y las descarta. Sin él, `playback.Speakers` (`speakers.go`), la tarjeta por defecto a través de PortAudio: una goroutine pide 20 ms a la sesión y los escribe, y espera mientras la cola de la tarjeta, de 200 ms, está llena; el ritmo es el de la tarjeta, y un corte suena hasta 200 ms después de medirse. Solo existe en un `dtn` compilado con `-tags portaudio`, que necesita cgo; en otro, `dtn play` sin `--headless` termina con `Unavailable` (`execute`, `cmd/dtn`; `speakers_none.go`). |
| **Protocolo** | Tuberías con `ffmpeg`; eventos hacia quien escucha la sesión. |

**Cómo decide.** `Session.fetch` pide todo segmento que empieza dentro de `DTN_BUFFER_SECONDS`. `Session.feed` entrega al decodificador solo el siguiente en orden. Empieza a sonar con `DTN_PREROLL_SECONDS` decodificados; un corte empieza cuando la salida pide y no hay, y termina con `DTN_RESUME_SECONDS`. `Session.read` reintenta un segmento con espera exponencial y variación aleatoria hasta `DTN_GIVE_UP_SECONDS`, y termina enseguida si ningún almacén lo tiene.

**Por qué así.** Decodificar y entregar las muestras con un reloj propio hace que un corte medido sea un corte que se oye («Cómo se reproduce una pista»). Medir la ventana en segundos protege siempre el mismo tiempo («Cuánto audio se pide por adelantado»).

**Si falla él.** Cae con `dtn`. No deja nada.

**Si falla aquello de lo que depende.** Si `ffmpeg` termina antes de tiempo o la salida no se abre, la sesión termina con `failed`. Una réplica que falla se sustituye sin que se note mientras quede audio en el búfer (G9).

### 3.7 Identidad y certificados (`internal/identity`, `dtn-certs`)

| | |
|---|---|
| **Responsabilidad** | Que cada proceso sepa con quién habla y qué papel tiene. |
| **Dónde corre** | `dtn-certs` en un contenedor sin red, al crear el sistema; la comprobación, en cada conexión de cada proceso. |
| **Entradas y salidas** | `dtn-certs` recibe papel y nombre y da certificado y clave. Cada conexión recibe el certificado del otro extremo y da su identidad (`dtn://PAPEL/NOMBRE`). |
| **Estado propio** | La autoridad y su clave, en `deploy/certs` de la máquina anfitriona; un certificado y una clave por nodo y por cliente. |
| **Depende de** | Nada en marcha: los certificados se emiten una vez. |
| **Protocolo** | TLS 1.3 mutuo, sin reanudación de sesiones. |

**Cómo decide.** El servidor exige y verifica el certificado del cliente (`Credentials.Server`). El cliente acepta solo el certificado `store/NOMBRE` que el archivo de miembros espera en esa dirección (`Credentials.Client`). El papel se convierte en permisos en `internal/rpc/access.go`.

**Por qué así.** TLS mutuo autentica los dos extremos con la misma garantía, también entre almacenes, y lleva el papel en el propio certificado («Quién puede hacer qué»).

**Si falla él.** No hay proceso que pueda caer. Un certificado caducado o ajeno impide arrancar o conectarse, como error de configuración.

**Si falla aquello de lo que depende.** Un almacén sin certificado válido cuenta como uno que no responde y no detiene a los clientes; si ninguno es de confianza, la orden termina con error de configuración.

### 3.8 Administración y herramientas del operador (`dtn-admin`, `cluster.sh`, `dtn-faults`)

| | |
|---|---|
| **Responsabilidad** | Arrancar y detener el sistema, provocar los fallos del modelo de fallos y reunir la evidencia: estado, estadísticas y registros de una operación. |
| **Dónde corre** | `cluster.sh` en la máquina anfitriona; `dtn-admin` y `dtn-faults` en contenedores de usar y tirar. |
| **Entradas y salidas** | Órdenes del operador (`up`, `kill`, `start`, `crash`, `freeze`, `resume`, `lose-disk`, `corrupt`, `netem`, `mute`, `partition`, `heal`, `status`, `stats`, `trace`). Salen el estado, las estadísticas, los registros de un `op_id` y `logs/faults.jsonl`. |
| **Estado propio** | `logs/faults.jsonl` y la clave de la autoridad. |
| **Depende de** | Docker y los almacenes. |
| **Protocolo** | Docker para los nodos; gRPC con certificado `admin` para `status` y `stats`. |

**Cómo decide.** No decide nada del sistema: cada orden hace una sola cosa y la anota. `cluster.sh trace OP_ID` une los registros de los nodos y del cliente y los ordena con `dtn-admin trace`.

**Por qué así.** Provocar fallos no es una operación del sistema: quien controla la máquina ya lo controla todo («Quién puede hacer qué»). Un contenedor auxiliar que entra en la red del nodo evita dar privilegios de red a los nodos.

**Si falla él.** Ninguna operación del sistema depende de él.

**Si falla aquello de lo que depende.** `stats` y `status` muestran qué almacenes no respondieron.

### 3.9 Panel web (`dtn panel`, `internal/panel`)

| | |
|---|---|
| **Responsabilidad** | Usar el sistema desde un navegador de la misma máquina: buscar, reproducir, subir y retirar, y ver qué almacén entrega cada segmento. Si se le pide al arrancar, también provocar fallos. No añade ninguna garantía: todo se puede hacer también con `dtn` y `cluster.sh`. |
| **Dónde corre** | En la máquina anfitriona, dentro del proceso `dtn panel`. Escucha en `127.0.0.1`, puerto 8410 por defecto. |
| **Entradas y salidas** | Entran las órdenes de la página y, al subir, el archivo de audio. Salen la página, las pistas encontradas, el estado de los almacenes y los eventos de la reproducción. |
| **Estado propio** | La reproducción en curso, una como mucho. |
| **Depende de** | La biblioteca del cliente (3.4), el motor de reproducción (3.6) y los certificados que recibe al arrancar: el de quien escucha y, si se añaden, los de `uploader` y `curator`. Para provocar fallos, `cluster.sh` (3.8). |
| **Protocolo** | HTTP en `127.0.0.1` hacia el navegador; hacia los almacenes, el mismo gRPC que `dtn`. |

**Cómo decide.** Para cada operación usa el certificado que la permite, y la página solo muestra las que están permitidas. Una orden de reproducir sustituye a la anterior, aunque esta todavía se esté abriendo. Pregunta a cada almacén cada 2 s si responde. Cada botón de fallo ejecuta una orden de `cluster.sh`, de una en una.

**Por qué así.** Usa el mismo motor que `dtn play`, así que lo que se ve es lo que se mide. Separar los certificados mantiene la regla de que ningún papel puede subir y retirar («El panel de la versión nativa»).

**Si falla él.** Se detiene la reproducción que llevaba. Los almacenes y los demás clientes no lo notan.

**Si falla aquello de lo que depende.** Un almacén caído aparece como «no responde», y la reproducción sigue con otra réplica. Si una operación falla, la página muestra la clase de error y el `op_id`.

---

## 4. Las diecisiete decisiones

El curso pide responder a diecisiete decisiones de diseño, y justificar como innecesaria la que no aplique. Cada una remite a sus secciones de decisions.md y a las garantías de la sección 1 que la hacen comprobable.

**1. Comunicación: qué protocolo une a los procesos.** gRPC con Protocol Buffers sobre TLS mutuo, con una conexión explícita por almacén y sin reintentos, reparto de carga, resolución de nombres ni proxies de gRPC: a qué almacén va cada petición y si se repite lo decide nuestro código. Toda petición lleva plazo; la cancelación llega al almacén; cada error viaja con su clase y sus campos; los objetos grandes y las respuestas que crecen van en flujos de 1 MiB. («Cómo se comunican los procesos», «Qué interfaz se ofrece».) G23, G24.

**2. Identidad: cómo se identifica cada cosa.** Un almacén tiene un nombre lógico (`store-3`) separado del proceso que lo ejecuta (su encarnación, que crece en cada arranque) y de su dirección. Un objeto se identifica por el SHA-256 de su contenido, y una pista por el de su manifiesto. Una operación lleva un `op_id` que crea el cliente y un número de intento por petición. Un cliente o un nodo se identifica por su certificado, `dtn://PAPEL/NOMBRE`. («Cómo sabe cada cliente qué almacenes existen», «Dónde viven los metadatos de cada pista», «Cómo se observa el sistema», «Quién puede hacer qué».) G18, G27.

**3. Descubrimiento y arranque: cómo encuentra un proceso el sistema.** Con el archivo de miembros, el mismo para todos, que da la IP fija de cada almacén, y con su propio certificado (`cluster.sh env NOMBRE` deja ambos en el entorno). No hay servicio de descubrimiento que pueda caer. Al conectarse, el saludo comprueba nombre, S, N y versión del protocolo; un almacén comprueba lo mismo con los demás al arrancar. («Cómo sabe cada cliente qué almacenes existen».) G17, G19.

**4. Pertenencia: cómo se representan los participantes.** El conjunto es fijo: los S almacenes del archivo de miembros. Lo que cambia es quién responde, y no hay una vista común de eso: cada cliente tiene su detector (sospechoso o no) y cada almacén sus sondeos (callado o perdido). Dos vistas distintas no hacen daño, porque los objetos no cambian y reponer es idempotente. («Cómo sabe cada cliente qué almacenes existen», «Cómo se detecta que un almacén falla».) G20, G22.

**5. Propiedad del estado: quién tiene la autoridad.** Ningún nodo. Un objeto inmutable no tiene versiones, así que no hace falta nadie que ordene sus escrituras: cualquier copia con el hash correcto vale. Metadatos y manifiestos son objetos más, en los mismos almacenes. Cada almacén es la única autoridad sobre sus propias copias: solo él las borra. El estado del detector es de cada cliente y no sale de él. («Dónde viven los metadatos de cada pista», «Qué se hace con los objetos que nadie usa».) G25, G44.

**6. Durabilidad: cuándo se puede confirmar.** Un almacén confirma un objeto cuando está escrito con `fsync`, renombrado y con el directorio forzado. Una escritura del cliente confirma con N almacenes. Una subida está confirmada cuando su manifiesto, escrito el último, tiene N réplicas; una retirada, cuando su lápida tiene N. Un error en una escritura no dice que no ocurriera: es resultado incierto, y repetir es seguro. («Cómo guarda un almacén sus objetos», «Cuándo se considera completa una subida».) G33–G36, G50.

**7. Replicación: qué se copia, dónde y por qué.** Todo objeto (segmentos, segmento inicial, original y manifiesto) tiene 3 réplicas de 5 almacenes, colocadas por *rendezvous hashing*; las lápidas van a los 5. Es la combinación más pequeña que tolera dos caídas al leer y al escribir, sin quórums, porque no hay versiones que reconciliar. («Cuántas copias guardar de cada objeto y en cuántos almacenes», «En qué almacenes se coloca cada réplica», «Cómo se retira una pista».) G1, G4, G5, G42.

**8. Consistencia: qué historias puede ver un cliente.** Un objeto se ve entero o no se ve; nunca en otra versión. Una búsqueda completa que empieza después de que una subida se confirmó la devuelve, y una que empieza después de que una retirada se confirmó ya no (G25, G40). Lo que un cliente sí puede ver: una pista visible sin estar confirmada (G35), una búsqueda incompleta a la que le faltan pistas, que lo dice, y, con 3 o más almacenes inalcanzables o en el lado pequeño de una partición, una retirada que todavía no le ha llegado (G48). La retirada es monótona: una vez vista en todos los almacenes, nadie vuelve a ver la pista. Cada cliente guarda su historia en `DTN_HISTORY_FILE` para comprobarlo. («Dónde viven los metadatos de cada pista», «Cómo se retira una pista», «Qué pasa durante una partición»; contract.md, § 2.6.)

**9. Reintentos: qué es seguro repetir.** Todo: leer no tiene efectos, escribir un objeto con el mismo hash deja un solo archivo, una subida repetida da el mismo identificador y una retirada ya cubierta no escribe otra lápida. Los duplicados se detectan por el contenido, no por el `op_id`. Repetir lo decide solo la aplicación, con espera exponencial y variación aleatoria, y dentro de un presupuesto por cliente. («Cuándo se considera completa una subida», «Qué hace el reproductor cuando una lectura falla», «Qué hace un almacén cuando está al máximo de peticiones».) G16, G23, G36.

**10. Detección de fallos: cómo se produce la sospecha y qué cambia.** Dos decisiones distintas. Cada cliente estima la latencia de cada almacén (Jacobson y Karels): el que vence su plazo de sospecha, corta la conexión o la rechaza pasa a sospechoso, deja de ser el preferido y se readmite cuando responde a un sondeo. Es rápido, local y no mueve datos. Cada almacén sondea a los demás y da por **perdido** al que lleva `DTN_STORE_LOST_SECONDS` sin responder: es lento, porque eso sí mueve datos. Un rechazo por saturación no es un fallo. («Cómo se detecta que un almacén falla».) G9, G54, G56.

**11. Política de partición: qué lado sigue con trabajo autoritativo.** Leer, en los dos lados. Subir y retirar exigen N = 3 almacenes alcanzables, que es mayoría de 5, así que solo un lado puede hacerlo. No hay escrituras contradictorias que reconciliar al sanar, solo copias y lápidas que faltan. («Qué pasa durante una partición».) G66–G70.

**12. Recuperación: qué pasa cuando un nodo vuelve.** Un almacén caído lo relanza su supervisor con el mismo nombre lógico y una encarnación nueva; toma el bloqueo de su carpeta, reconstruye el índice desde el disco y solo entonces responde. Nada de lo que guardaba puede estar desactualizado, como mucho le falta algo, y eso lo repone la reparación. Un nodo entero vuelve cuando el operador lo arranca; si vuelve sin disco, responde con el inventario vacío y la reparación le repone lo que falte para N. («Qué pasa cuando un almacén cae y vuelve».) G50, G58.

**13. Reconciliación: cómo se reparan las réplicas.** Las réplicas no pueden divergir, porque no cambian: solo pueden faltar, sobrar o estar dañadas. Cada almacén compara inventarios con los demás en una sola petición (`survey`) cada `DTN_REPAIR_INTERVAL_SECONDS` y cuando alguien cae, vuelve o se pierde; repone lo que le toca, aparta a cuarentena lo dañado para que se reponga y recorta sus copias de más cuando responden todos. («Cómo se recupera la redundancia perdida», «Cómo se detecta la corrupción».) G52, G54–G59.

**14. Planificación: quién decide dónde corre el trabajo. No aplica.** No hay trabajos que repartir entre nodos: cada almacén corre en un nodo fijo, con su disco; el trabajo de una reproducción o una subida corre en el cliente que la pide; y la reparación la hace el almacén que tiene la copia. Dónde va cada réplica no es planificación sino colocación de datos, y la decide una función pura (decisión 7). Un planificador sería un componente que puede caer y que no tendría nada que elegir. Lo más parecido, el reparto entre réplicas al leer, lo decide cada cliente con sus propias peticiones en curso («De qué réplica se lee»).

**15. Contrapresión: qué impide que la sobrecarga crezca sin límite.** Cada almacén atiende como mucho `DTN_STORE_CONCURRENCY` peticiones, de ellas `DTN_BACKGROUND_CONCURRENCY` de fondo, y rechaza las demás en el acto; el cliente pide a otra réplica o espera. Cada reproducción pide solo lo que cabe en su ventana; cada subida escribe como mucho `DTN_UPLOAD_PARALLELISM` objetos a la vez; los reintentos y duplicaciones tienen presupuesto; una subida tiene tamaño y duración máximos. Nada se pone en cola sin límite. («Cuántas peticiones atiende a la vez un almacén», «Qué hace un almacén cuando está al máximo de peticiones», «Cuánto audio se pide por adelantado», «Cómo se escribe durante una subida».) G16, G53.

**16. Observabilidad: qué evidencia muestra cada cambio y cada fallo.** Cada proceso escribe una línea JSON por evento con `node`, `incarnation`, `op_id` y `attempt`; el almacén, dos por petición (llegada y resultado) y una por cada conexión o petición rechazada. `cluster.sh trace OP_ID` reúne los de todos los procesos. `stats` da por almacén peticiones en curso, rechazos, latencias y lo que hizo la reparación. Cada cliente guarda la historia de sus operaciones, y `logs/faults.jsonl` la de los fallos provocados. Las reproducciones emiten sus eventos (`source_switch`, `stall_start`…). («Cómo se observa el sistema».)

**17. Seguridad: quién puede hacer qué y cómo se hace cumplir.** TLS mutuo en todas las conexiones, con una autoridad propia y el papel en el certificado. Cada almacén comprueba el papel antes de cada petición y, al escribir, la clase del objeto, que solo conoce por sus bytes. Nadie puede pedir a un almacén que borre. («Quién puede hacer qué».) G46, G71–G75.

---

## 5. De Ray a la versión nativa

Qué hacía Ray por el prototipo (el mapa de dependencias de la Fase 1, [middleware.md](../middleware.md)), qué se podía poner en su lugar y qué hace ahora cada componente nativo. Lo que ya era código propio en el prototipo (colocación, detector, cambio de fuente, reproducción, reparación, durabilidad e idempotencia) no cambia de diseño: solo cambia cómo le llega cada llamada.

| Requisito | Fase 1 (Ray) | Candidatos nativos | Elegido | Razón y coste |
|---|---|---|---|---|
| Cada almacén en su propio proceso, separado del cliente | Actores (`@ray.remote`); `raylet` arranca el proceso | Procesos de una máquina; espacios de nombres de red; un contenedor por nodo; máquinas virtuales | Un contenedor por nodo con `dtn-node` y `dtn-store` (`deploy/cluster.sh`, `cmd/dtn-node`) | Permite apagar un nodo entero y dañar su red. Coste: los nodos comparten la máquina física. |
| Encontrar un almacén por su nombre | Actores con nombre registrados en `gcs_server`; `ray.get_actor` | Lista estática; registro con *leases*; *gossip* | Archivo de miembros con IP fijas, saludo y certificado con el nombre (`internal/members`, `rpc.Conn.Handshake`, `Credentials.Client`) | El conjunto no cambia, así que una lista fija es más simple y no puede caer. Coste: cambiar una dirección exige editar el archivo. |
| Que la caída de un proceso no deje al sistema sin nadie que encuentre ni relance almacenes | No se cumplía: `gcs_server` único; si cae, a los 60 s se cierran todos los procesos de Ray | Registro replicado; ningún componente central | Ningún componente central: cada proceso lee el archivo de miembros y cada nodo tiene su supervisor | Desaparece el punto único de fallo del middleware. |
| Los almacenes siguen vivos al terminar la orden que los arrancó | `lifetime="detached"` | Servicio del sistema operativo; contenedor independiente | Contenedores creados por `cluster.sh up`, independientes de cualquier orden | Ninguna orden `dtn` es padre de un almacén. |
| No arrancar dos veces el mismo almacén | `get_if_exists=True` en el registro de actores | Registro único; bloqueo de la carpeta | Bloqueo exclusivo `flock` de la carpeta (`Store.lock`) y un certificado por nombre | Protege también de un volumen montado por error en dos nodos. |
| Relanzar un almacén caído | `max_restarts=-1`: `gcs_server` lo reconstruye y `raylet` lo arranca | Política de reinicio de Docker; servicio del sistema; supervisor propio; nadie | Supervisor propio con espera creciente (`supervise`); Docker con `--restart no` | La decisión queda en el sistema y se registra. Vuelve en 0,1 s. Coste: un nodo entero no vuelve solo. |
| Llevar una petición y sus bytes a un almacén | `.remote()`: serialización de Ray por una conexión directa | Protocolo propio sobre TCP; HTTP con JSON; gRPC | gRPC con Protocol Buffers, una conexión por almacén (`rpc.Dial`) | Tipos, plazos, cancelación y flujos sin programarlos. Coste: hay que apagar lo que gRPC decide solo y vigilar las conexiones con `keepalive`. |
| Mover objetos grandes | Hasta 100 KiB en el mensaje; los mayores, por el almacén de objetos compartido de la máquina | Mensaje único con un límite alto; troceo propio; flujo | Flujo de trozos de 1 MiB en `put` y `get`; `search`, `inventory` y `survey` también en flujo | Ningún objeto entero en memoria y ninguna respuesta pasa del límite de 4 MiB de gRPC. |
| Pedir a varios almacenes a la vez y esperar con plazo | `ObjectRef` y `ray.wait` | Hilos con colas; tareas ligeras con canales y contextos | Tareas de Go, canales y contextos con plazo (`scatter`, `GetTraced`, `alarm`) | Un plazo vencido termina la espera y la petición. |
| Anular la petición duplicada que sobra | `ray.cancel`: solo anula la que espera hilo | Cancelar en el acto; dejarla hasta su plazo | La cancelación de gRPC llega al almacén, pero la que pierde se deja hasta su plazo de sospecha (`Cluster.linger`) | Cancelándola enseguida, un almacén colgado nunca llegaría a sospechoso. Coste: una réplica lenta termina de enviar algo que ya no hace falta. |
| Errores con significado entre procesos | Ray serializa la excepción con su clase y sus campos | Códigos HTTP; estado de gRPC con detalle | Código de estado de gRPC y un detalle con la clase, la saturación y el `op_id` (`toStatus`, `fromStatus` en `internal/rpc/rpc.go`) | `NotFound`, `Unavailable`, `Corrupt`, `Invalid`, `Conflict` y `Forbidden` llegan como tales. |
| Enterarse de que un almacén cayó | `RayActorError`: `raylet`, su padre, lo ve morir | Latidos; plazos; errores de conexión | Conexión rechazada, conexión cortada o plazo vencido cuentan como fallo en el detector; `keepalive` cada 10 s | No hay ningún padre común que vea morir a un almacén. |
| Enterarse de que un almacén se colgó | Ninguno: Ray no lo detecta | Plazo fijo; plazo adaptativo | Detector adaptativo por almacén con sospecha y readmisión (`internal/detector`), y sondeos de los almacenes | Lo mismo que ya hacía el prototipo, ahora también para las caídas. |
| No repetir sin saber si es seguro | `max_task_retries=0` | Reintentos de gRPC; reintentos de la aplicación | Reintentos de gRPC apagados; repite solo la aplicación, con presupuesto (`WithDisableRetry`, `budget`) | Solo la aplicación sabe qué es idempotente. |
| Limitar la concurrencia de un almacén y rechazar al saturarse | `max_concurrency`: hilos y una cola; Ray no responde «ocupado» | Cola sin límite; cola acotada; rechazo inmediato | Rechazo inmediato con `Unavailable` de saturación y límite aparte para el trabajo de fondo (`Store.admit`) | El cliente se entera enseguida y pide a otra réplica. |
| Provocar los fallos del modelo de fallos | La administración pide el PID al actor y le envía señales; Ray lo relanza | — | `cluster.sh`: `crash`, `freeze`, `resume`, `kill`, `start`, `lose-disk`, `corrupt`, `netem`, `mute`, `partition`, `heal`, con `dtn-faults` para la red | Se añaden la caída de un nodo entero y los fallos de red, que el prototipo no podía provocar. |
| Arrancar aunque las CPU estén reservadas | `num_cpus=0` | — | No hace falta: no hay reparto de recursos | Cada almacén tiene su propio nodo. |
| Cada almacén corre donde están sus datos | El planificador de Ray, con un solo nodo | Planificador; asignación fija | Asignación fija: cada nodo es un contenedor con su volumen y su IP | Sin planificador (decisión 14). |
| El código del sistema en cada proceso | `runtime_env` con `py_modules` | Copiar los programas a cada nodo; una imagen | Una imagen con los ejecutables de Go (`deploy/Dockerfile`), y la versión del protocolo en el saludo | Todos los nodos ejecutan la misma versión, y uno de otra versión no se entiende con los demás. |
| Registros para diagnosticar cada petición | Los actores escriben en los registros de la sesión de Ray; los clientes, en `DTN_LOG_FILE` | Colector de trazas; registros estructurados | Una línea JSON por evento en cada proceso, con `op_id` e intento; `cluster.sh trace` los reúne | No hace falta otro servicio: el `op_id` une los registros. |
| Identidad y permisos | Ninguno: todo en una máquina de confianza | Clave compartida; tokens; TLS mutuo | TLS mutuo con el papel en el certificado (`internal/identity`, `internal/rpc/access.go`) | Los almacenes se autentican entre sí con la misma garantía. Coste: emitir y repartir certificados, sin revocación. |
| Reparar la redundancia | Un agente de reparación único, un actor que Ray relanza | Agente único; varios con un responsable elegido; dentro de cada almacén | Dentro de cada almacén (`internal/repair`) | Mientras quede un almacén vivo, hay quien repare. Coste: cada almacén pide los inventarios de los demás. |
