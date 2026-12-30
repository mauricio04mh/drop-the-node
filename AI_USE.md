# Uso de inteligencia artificial

Declaración de cómo se ha usado la IA en este proyecto. Los dos integrantes hemos trabajado con asistentes de IA durante todo el desarrollo, y esta página dice para qué, qué decidimos nosotros y cómo comprobamos lo que la IA produjo.

```yaml
ai_use:
  used: true
  tools:
    - Claude (Anthropic), a través de Claude Code
  activities:
    - discusión de arquitectura y comparación de variantes de cada decisión de diseño
    - implementación del código del prototipo (Python y Ray) y de la versión nativa (Go)
    - generación de pruebas
    - depuración
    - revisión de código
    - redacción de la documentación
    - diseño y programación de los experimentos E1 a E6, y ejecución de parte de ellos
    - análisis de resultados
    - diseño y programación de los paneles web
  verification:
    - suite de pruebas automáticas
    - pruebas con almacenes reales de Ray (caída de procesos, almacenes congelados, copias dañadas)
    - pruebas con nodos reales de la versión nativa (nodos apagados, red partida, discos vaciados)
    - la misma batería de pruebas de contrato contra las dos versiones
    - experimentos E1 y E2 con sus registros en bruto, ejecutados por nosotros en nuestro ordenador
    - experimentos E3 a E6 con sus registros en bruto
    - revisión manual del código y de los pull requests
    - pruebas manuales hechas por nosotros
    - comprobación de lo que la IA afirmaba de Ray con pruebas, documentación oficial y código fuente
```

## Qué hizo la IA

La IA nos ayudó en prácticamente todas las partes del proyecto:

- **Código del prototipo:** los almacenes, la colocación de réplicas, el detector de fallos, las lecturas duplicadas, el agente de reparación, las operaciones de pista, la orden `dtn`, el motor de reproducción y la administración.
- **Código de la versión nativa:** los almacenes y su interfaz gRPC, la replicación en el cliente, la reparación dentro de cada almacén, el supervisor, los certificados y los papeles, la reproducción, la orden `dtn`, el despliegue de los nodos y las órdenes que provocan fallos.
- **Paneles web:** su diseño, el servidor y la página.
- **Pruebas:** las pruebas unitarias, las pruebas contra almacenes reales de Ray y contra nodos reales, las de contrato comunes a las dos versiones y las que fijan comportamientos de Ray de los que depende el diseño.
- **Experimentos E1 y E2:** su diseño, los scripts, las predicciones propuestas y el borrador de los informes.
- **Experimentos E3 a E6:** su diseño, los programas que los ejecutan, las predicciones propuestas, el análisis de los datos y el borrador de los textos.
- **Documentación:** el contrato, las decisiones, el diagrama de arquitectura, el mapa de dependencias del middleware y las guías.
- **Revisión y depuración:** lectura de código y de pull requests, y búsqueda de las causas de fallos.

## Qué decidimos nosotros

Las decisiones del sistema las tomamos nosotros. La IA propuso variantes, con lo que cuesta cada una, y dio una recomendación; nosotros elegimos, y cuando una decisión cambió, la cambiamos nosotros. Las decisiones y las variantes que se valoraron están en `docs/decisions.md`.

Algunas propuestas de la IA que no aceptamos tal cual:

- **Quién puede subir y retirar.** Para que el panel pudiera hacer las dos cosas, la IA propuso ampliar el papel `curator` y que también subiera. Preferimos no tocar los permisos: el panel recibe varios certificados y usa en cada operación el que la permite.
- **Comprobar cada segmento al subir.** La primera propuesta casi duplicaba el tiempo de preparar una pista. Necesitábamos una más barata, y la que se quedó reparte los segmentos en bloques entre los núcleos.

## Cómo comprobamos lo que produjo la IA

- **Pruebas automáticas:** cientos de pruebas en cada versión, y una batería de contrato que se ejecuta igual contra las dos. En el prototipo, algunas corren contra una implementación en memoria y contra almacenes reales de Ray con la misma batería, para que no puedan divergir.
- **Fallos provocados:** matamos, congelamos y dañamos almacenes mientras suena una pista, tanto en pruebas como desde la administración y el panel. En la versión nativa, además, apagamos nodos, partimos y ralentizamos la red y vaciamos discos.
- **Experimentos E1 y E2:** las predicciones se escribieron antes de ejecutar. Las 35 ejecuciones originales de E1 se hicieron en una máquina virtual de 2 CPU, con la IA. Después ejecutamos nosotros E1 en nuestro portátil (12 CPU, 2 repeticiones por caso) y E2 completo (27 ejecuciones con 1, 4 y 8 clientes a la vez), y contrastamos los resultados con las predicciones y con la tabla original. Los registros en bruto de cada máquina están en `docs/experiments/`.
- **Experimentos E3 a E6:** la IA nos ayudó a ejecutarlos y a tener más casos de prueba en distintas máquinas Linux, con las predicciones escritas antes. Los registros en bruto también están en `docs/experiments/`.
- **Lectura y revisión:** leímos el código y los documentos generados, y revisamos los pull requests antes de mezclarlos.
- **Pruebas manuales:** hemos probado el sistema a mano nosotros.
- **Lo que se afirma de Ray:** cuando la IA decía cómo se comporta Ray, lo comprobamos con una prueba, con la documentación oficial de la versión que usamos o con su código fuente. El mapa de dependencias indica, fila por fila, cuál de las tres es la evidencia.

## Errores de la IA que encontramos

Tratamos lo que la IA producía como una propuesta que había que comprobar. Algunos ejemplos de errores que aparecieron al hacerlo:

- Se afirmó que un actor con `num_cpus=0` solo importaba en un nodo sin CPU. Una prueba mostró que importa siempre que las CPU que cuenta Ray estén reservadas.
- Se describió la comunicación con ffmpeg como una tubería en todos los casos. Al revisar el código resultó que al subir se usan archivos y solo al reproducir hay tuberías.
- El agente de reparación daba por caídos a los cinco almacenes si uno estaba congelado. Lo vimos al congelar un almacén desde el panel, y lo corregimos con una consulta única por almacén y una prueba.
- En el panel nativo, dos órdenes de reproducir a la vez abrían dos canciones, y una ya no se podía detener. Apareció al revisar el código, y hay una prueba para las dos órdenes simultáneas.

## Responsabilidad

Somos responsables de todo lo que contiene el repositorio, lo haya escrito una persona o una IA, y de poder explicarlo y modificarlo.
